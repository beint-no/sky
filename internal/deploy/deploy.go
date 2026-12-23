package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/beint-no/sky/internal/assets"
	"github.com/beint-no/sky/internal/bundler"
	"github.com/beint-no/sky/internal/cfapi"
	"github.com/beint-no/sky/pkg/config"
)

// Options controls a `sky deploy` run.
type Options struct {
	Dir         string
	Mode        string
	Env         string
	DryRun      bool
	Minify      bool
	SourceMap   bool
	SecretsFile string
	Secrets     map[string]string
	Client      *cfapi.Client // Optional injected client (tests); built from env if nil.
}

// Timing reports wall-clock durations for each deployment phase.
type Timing struct {
	ConfigMs int64 `json:"config_ms"`
	BundleMs int64 `json:"bundle_ms"`
	AssetsMs int64 `json:"assets_ms"`
	UploadMs int64 `json:"upload_ms"`
	RoutesMs int64 `json:"routes_ms"`
	TotalMs  int64 `json:"total_ms"`
}

// Result summarizes the outcome of a deploy (or dry-run).
type Result struct {
	WorkerName    string                   `json:"worker_name"`
	Format        config.Format            `json:"format"`
	DryRun        bool                     `json:"dry_run"`
	AssetsOnly    bool                     `json:"assets_only"`
	MainModule    string                   `json:"main_module,omitempty"`
	BundleBytes   int                      `json:"bundle_bytes,omitempty"`
	GzipBytes     int                      `json:"gzip_bytes,omitempty"`
	BundleWarns   []string                 `json:"bundle_warnings,omitempty"`
	AssetsTotal   int                      `json:"assets_total,omitempty"`
	AssetsUpload  *cfapi.AssetUploadResult `json:"assets_upload,omitempty"`
	WorkerETag    string                   `json:"worker_etag,omitempty"`
	URLs          []string                 `json:"urls,omitempty"`
	Crons         []string                 `json:"crons,omitempty"`
	Metadata      map[string]any           `json:"metadata,omitempty"`
	Timing        Timing                   `json:"timing"`
}

// Run executes the end-to-end deployment pipeline:
// config parse -> esbuild bundle -> static assets scan & upload -> worker upload -> subdomain/domains/routes/crons sync.
func Run(ctx context.Context, opts Options) (*Result, error) {
	totalStart := time.Now()
	res := &Result{DryRun: opts.DryRun}

	// 1. Load config (pure Go, zero Node).
	t0 := time.Now()
	cfg, err := config.Load(opts.Dir, config.LoadOptions{
		Mode: opts.Mode,
		Env:  opts.Env,
	})
	if err != nil {
		return nil, err
	}
	res.Timing.ConfigMs = time.Since(t0).Milliseconds()
	res.WorkerName = cfg.Name
	res.Format = cfg.Format

	// Load optional secrets file.
	secrets := make(map[string]string)
	for k, v := range opts.Secrets {
		secrets[k] = v
	}
	if opts.SecretsFile != "" {
		raw, err := os.ReadFile(opts.SecretsFile)
		if err != nil {
			return nil, fmt.Errorf("read secrets file %q: %w", opts.SecretsFile, err)
		}
		var fileSecrets map[string]string
		if err := json.Unmarshal(raw, &fileSecrets); err != nil {
			return nil, fmt.Errorf("parse secrets file %q as JSON object of string values: %w", opts.SecretsFile, err)
		}
		for k, v := range fileSecrets {
			secrets[k] = v
		}
	}

	// 2. Bundle Worker script in-memory with embedded esbuild.
	t0 = time.Now()
	bundleRes, err := bundler.Bundle(cfg, bundler.Options{
		Minify:    opts.Minify,
		SourceMap: opts.SourceMap,
	})
	if err != nil {
		return nil, err
	}
	res.Timing.BundleMs = time.Since(t0).Milliseconds()
	res.AssetsOnly = bundleRes.AssetsOnly
	res.MainModule = bundleRes.MainModule
	res.BundleBytes = bundleRes.TotalBytes
	res.GzipBytes = bundleRes.GzipBytes
	res.BundleWarns = bundleRes.Warnings

	// 3. Scan static assets if configured.
	var assetBundle *assets.Bundle
	if cfg.HasAssets() {
		t0 = time.Now()
		assetBundle, err = assets.Scan(cfg.AssetsDirAbs())
		if err != nil {
			return nil, err
		}
		res.AssetsTotal = len(assetBundle.Files)
		res.Timing.AssetsMs = time.Since(t0).Milliseconds()
	}

	// Dry-run stops before touching Cloudflare's API.
	if opts.DryRun {
		dryJWT := ""
		if assetBundle != nil {
			dryJWT = "<dry-run-assets-jwt>"
		}
		res.Metadata = cfapi.BuildWorkerMetadata(cfapi.UploadWorkerRequest{
			Config:      cfg,
			Bundle:      bundleRes,
			Assets:      assetBundle,
			AssetsJWT:   dryJWT,
			Secrets:     secrets,
			KeepSecrets: true,
		}, nil)
		for _, d := range cfg.Domains {
			res.URLs = append(res.URLs, "https://"+d)
		}
		for _, r := range cfg.Routes {
			res.URLs = append(res.URLs, r.Pattern)
		}
		res.Crons = cfg.Crons
		res.Timing.TotalMs = time.Since(totalStart).Milliseconds()
		return res, nil
	}

	// 4. Create Cloudflare API client.
	client := opts.Client
	if client == nil {
		client, err = cfapi.NewFromEnv(cfg.AccountID)
		if err != nil {
			return nil, err
		}
	}

	// 5. Upload static assets (content-hashed 3-step session).
	var assetsJWT string
	if assetBundle != nil {
		t0 = time.Now()
		uploadRes, err := client.UploadAssets(ctx, cfg.Name, assetBundle)
		if err != nil {
			return nil, err
		}
		assetsJWT = uploadRes.JWT
		res.AssetsUpload = uploadRes
		res.Timing.AssetsMs += time.Since(t0).Milliseconds()
	}

	// 6. Upload Worker script + metadata.
	t0 = time.Now()
	workerRes, err := client.UploadWorker(ctx, cfapi.UploadWorkerRequest{
		Config:      cfg,
		Bundle:      bundleRes,
		Assets:      assetBundle,
		AssetsJWT:   assetsJWT,
		Secrets:     secrets,
		KeepSecrets: true,
	})
	if err != nil {
		return nil, err
	}
	res.WorkerETag = workerRes.ETag
	res.Timing.UploadMs = time.Since(t0).Milliseconds()

	// 7. Post-deploy sync: subdomain, custom domains, zone routes, cron triggers.
	t0 = time.Now()
	wantWorkersDev := true
	if cfg.WorkersDev != nil {
		wantWorkersDev = *cfg.WorkersDev
	} else if len(cfg.Domains) > 0 || len(cfg.Routes) > 0 {
		wantWorkersDev = false
	}
	wantPreviews := false
	if cfg.PreviewURLs != nil {
		wantPreviews = *cfg.PreviewURLs
	} else if cfg.WorkersDev != nil && *cfg.WorkersDev {
		wantPreviews = true
	}

	if cfg.WorkersDev != nil || cfg.PreviewURLs != nil {
		if _, err := client.SetSubdomain(ctx, cfg.Name, wantWorkersDev, wantPreviews); err != nil {
			return nil, err
		}
	}
	if wantWorkersDev {
		if sub, err := client.GetAccountSubdomain(ctx); err == nil && sub != "" {
			res.URLs = append(res.URLs, fmt.Sprintf("https://%s.%s.workers.dev", cfg.Name, sub))
		}
	}

	if len(cfg.Domains) > 0 {
		if _, err := client.SyncCustomDomains(ctx, cfg.Name, cfg.Domains); err != nil {
			return nil, err
		}
		for _, d := range cfg.Domains {
			res.URLs = append(res.URLs, "https://"+d)
		}
	}

	if len(cfg.Routes) > 0 {
		syncedRoutes, err := client.SyncRoutes(ctx, cfg.Name, cfg.Routes)
		if err != nil {
			return nil, err
		}
		res.URLs = append(res.URLs, syncedRoutes...)
	}

	if len(cfg.Crons) > 0 {
		if err := client.SyncCrons(ctx, cfg.Name, cfg.Crons); err != nil {
			return nil, err
		}
		res.Crons = cfg.Crons
	}

	res.Timing.RoutesMs = time.Since(t0).Milliseconds()
	res.Timing.TotalMs = time.Since(totalStart).Milliseconds()
	return res, nil
}
