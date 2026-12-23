package cfapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/beint-no/sky/internal/assets"
)

const (
	defaultBulkUploadConcurrency   = 3
	defaultSingleUploadConcurrency = 10
)

// AssetUploadResult summarizes a 3-step Cloudflare Workers Static Assets upload.
type AssetUploadResult struct {
	JWT             string `json:"-"`
	TotalFiles      int    `json:"total_files"`
	UploadedFiles   int    `json:"uploaded_files"`
	ReusedFiles     int    `json:"reused_files"`
	UploadedBytes   int64  `json:"uploaded_bytes"`
	BucketsUploaded int    `json:"buckets_uploaded"`
	SingleAssetMode bool   `json:"single_asset_mode"`
}

type uploadSessionResponse struct {
	JWT     string     `json:"jwt"`
	Buckets [][]string `json:"buckets"`
}

type assetUploadResponse struct {
	JWT string `json:"jwt"`
}

type uploadJWTClaims struct {
	WranglerSingleAssetUploads bool `json:"wrangler_single_asset_uploads"`
	EdgeKVUploadConcurrency    int  `json:"edge_kv_upload_concurrency"`
}

// UploadAssets performs Cloudflare's content-hashed static asset upload:
//  1. POST /accounts/{id}/workers/scripts/{name}/assets-upload-session
//  2. Concurrent upload of only missing buckets (or individual files in single-asset mode)
//  3. Returns completion JWT for attachment to the Worker script upload metadata.
func (c *Client) UploadAssets(ctx context.Context, scriptName string, bundle *assets.Bundle) (*AssetUploadResult, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}

	sessionPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/assets-upload-session",
		url.PathEscape(accountID), url.PathEscape(scriptName))

	var session uploadSessionResponse
	if err := c.doJSON(ctx, http.MethodPost, sessionPath, map[string]any{
		"manifest": bundle.Manifest,
	}, &session, nil); err != nil {
		return nil, fmt.Errorf("start asset upload session: %w", err)
	}

	// Flatten requested hashes to count files to upload.
	var missingCount int
	for _, b := range session.Buckets {
		missingCount += len(b)
	}

	claims := decodeUploadJWTClaims(session.JWT)
	res := &AssetUploadResult{
		TotalFiles:      len(bundle.Files),
		UploadedFiles:   missingCount,
		ReusedFiles:     len(bundle.Files) - missingCount,
		SingleAssetMode: claims.WranglerSingleAssetUploads,
	}

	if missingCount == 0 {
		if session.JWT == "" {
			return nil, errors.New("asset upload session returned no buckets and no completion jwt")
		}
		res.JWT = session.JWT
		return res, nil
	}

	// Build work items: either 1 file per request (single-asset mode) or 1 bucket per request (bulk base64 mode).
	var workBuckets [][]string
	concurrency := defaultBulkUploadConcurrency
	if claims.WranglerSingleAssetUploads {
		concurrency = defaultSingleUploadConcurrency
		if claims.EdgeKVUploadConcurrency > 0 {
			concurrency = claims.EdgeKVUploadConcurrency
		}
		for _, b := range session.Buckets {
			for _, h := range b {
				workBuckets = append(workBuckets, []string{h})
			}
		}
	} else {
		workBuckets = session.Buckets
	}

	if concurrency > len(workBuckets) {
		concurrency = len(workBuckets)
	}
	if concurrency < 1 {
		concurrency = 1
	}

	uploadCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan []string)
	var (
		wg            sync.WaitGroup
		mu            sync.Mutex
		completionJWT string
		uploadedBytes int64
		firstErr      error
	)

	worker := func() {
		defer wg.Done()
		for bucket := range jobs {
			if uploadCtx.Err() != nil {
				return
			}
			var jwt string
			var nBytes int64
			var err error
			if claims.WranglerSingleAssetUploads {
				jwt, nBytes, err = c.uploadSingleAsset(uploadCtx, accountID, session.JWT, bundle, bucket[0])
			} else {
				jwt, nBytes, err = c.uploadBulkBucket(uploadCtx, accountID, session.JWT, bundle, bucket)
			}
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			uploadedBytes += nBytes
			if jwt != "" {
				completionJWT = jwt
			}
			mu.Unlock()
		}
	}

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go worker()
	}

	for _, b := range workBuckets {
		select {
		case <-uploadCtx.Done():
			break
		case jobs <- b:
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	if completionJWT == "" {
		return nil, errors.New("asset upload completed without receiving a completion jwt from Cloudflare")
	}

	res.JWT = completionJWT
	res.UploadedBytes = uploadedBytes
	res.BucketsUploaded = len(workBuckets)
	return res, nil
}

func (c *Client) uploadSingleAsset(ctx context.Context, accountID, uploadJWT string, bundle *assets.Bundle, hash string) (string, int64, error) {
	f, ok := bundle.ByHash[hash]
	if !ok {
		return "", 0, fmt.Errorf("cloudflare requested unknown asset hash %q", hash)
	}
	data, err := os.ReadFile(f.AbsPath)
	if err != nil {
		return "", 0, fmt.Errorf("read asset %q: %w", f.Path, err)
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/assets/upload/%s",
		url.PathEscape(accountID), url.PathEscape(hash))
	var resp assetUploadResponse
	if err := c.doRequest(ctx, http.MethodPost, apiPath, f.ContentType, data, uploadJWT, nil, &resp); err != nil {
		return "", 0, fmt.Errorf("upload asset %s: %w", f.Path, err)
	}
	return resp.JWT, int64(len(data)), nil
}

func (c *Client) uploadBulkBucket(ctx context.Context, accountID, uploadJWT string, bundle *assets.Bundle, hashes []string) (string, int64, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	var rawBytes int64

	for _, hash := range hashes {
		f, ok := bundle.ByHash[hash]
		if !ok {
			return "", 0, fmt.Errorf("cloudflare requested unknown asset hash %q", hash)
		}
		data, err := os.ReadFile(f.AbsPath)
		if err != nil {
			return "", 0, fmt.Errorf("read asset %q: %w", f.Path, err)
		}
		rawBytes += int64(len(data))

		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, hash, hash))
		h.Set("Content-Type", f.ContentType)
		part, err := mw.CreatePart(h)
		if err != nil {
			return "", 0, err
		}
		b64 := base64.StdEncoding.EncodeToString(data)
		if _, err := part.Write([]byte(b64)); err != nil {
			return "", 0, err
		}
	}
	if err := mw.Close(); err != nil {
		return "", 0, err
	}

	apiPath := fmt.Sprintf("/accounts/%s/workers/assets/upload?base64=true", url.PathEscape(accountID))
	var resp assetUploadResponse
	if err := c.doRequest(ctx, http.MethodPost, apiPath, mw.FormDataContentType(), body.Bytes(), uploadJWT, nil, &resp); err != nil {
		return "", 0, fmt.Errorf("upload asset bucket (%d files): %w", len(hashes), err)
	}
	return resp.JWT, rawBytes, nil
}

func decodeUploadJWTClaims(token string) uploadJWTClaims {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return uploadJWTClaims{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return uploadJWTClaims{}
	}
	var claims uploadJWTClaims
	_ = json.Unmarshal(payload, &claims)
	return claims
}
