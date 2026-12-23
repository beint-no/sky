package cfapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const DefaultBaseURL = "https://api.cloudflare.com/client/v4"

// APIError is a single error/message item inside a Cloudflare v4 API response envelope.
type APIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// RequestError captures a failed HTTP/API call against Cloudflare.
type RequestError struct {
	Method     string
	Path       string
	StatusCode int
	Errors     []APIError
	RawBody    string
}

func (e *RequestError) Error() string {
	if len(e.Errors) > 0 {
		parts := make([]string, 0, len(e.Errors))
		for _, item := range e.Errors {
			parts = append(parts, fmt.Sprintf("[%d] %s", item.Code, item.Message))
		}
		return fmt.Sprintf("cloudflare %s %s (HTTP %d): %s", e.Method, e.Path, e.StatusCode, strings.Join(parts, "; "))
	}
	body := strings.TrimSpace(e.RawBody)
	if len(body) > 300 {
		body = body[:300] + "..."
	}
	return fmt.Sprintf("cloudflare %s %s failed with HTTP %d: %s", e.Method, e.Path, e.StatusCode, body)
}

// IsNotFound reports whether the error represents a missing Worker/resource.
func (e *RequestError) IsNotFound() bool {
	if e.StatusCode == http.StatusNotFound {
		return true
	}
	for _, item := range e.Errors {
		if item.Code == 10007 || item.Code == 10092 {
			return true
		}
	}
	return false
}

// HasCode reports whether any Cloudflare error code matches code.
func (e *RequestError) HasCode(code int) bool {
	for _, item := range e.Errors {
		if item.Code == code {
			return true
		}
	}
	return false
}

type apiEnvelope struct {
	Success  bool            `json:"success"`
	Errors   []APIError      `json:"errors"`
	Messages []APIError      `json:"messages"`
	Result   json.RawMessage `json:"result"`
}

// Client talks directly to Cloudflare's REST API v4 with zero Node/wrangler dependency.
type Client struct {
	BaseURL    string
	APIToken   string
	APIKey     string
	APIEmail   string
	AccountID  string
	HTTPClient *http.Client
	MaxRetries int
	UserAgent  string

	mu        sync.Mutex
	zoneCache map[string]string
}

// NewFromEnv constructs a Client from standard Cloudflare environment variables
// (CLOUDFLARE_API_TOKEN or CLOUDFLARE_API_KEY + CLOUDFLARE_EMAIL, and optional
// CLOUDFLARE_ACCOUNT_ID).
func NewFromEnv(accountIDOverride string) (*Client, error) {
	token := strings.TrimSpace(os.Getenv("CLOUDFLARE_API_TOKEN"))
	apiKey := strings.TrimSpace(os.Getenv("CLOUDFLARE_API_KEY"))
	apiEmail := strings.TrimSpace(os.Getenv("CLOUDFLARE_EMAIL"))
	accountID := strings.TrimSpace(accountIDOverride)
	if accountID == "" {
		accountID = strings.TrimSpace(os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	}

	if token == "" && (apiKey == "" || apiEmail == "") {
		return nil, errors.New("missing Cloudflare credentials: set CLOUDFLARE_API_TOKEN (or CLOUDFLARE_API_KEY + CLOUDFLARE_EMAIL)")
	}

	baseURL := strings.TrimSpace(os.Getenv("CLOUDFLARE_API_BASE_URL"))
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}

	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIToken:   token,
		APIKey:     apiKey,
		APIEmail:   apiEmail,
		AccountID:  accountID,
		HTTPClient: defaultHTTPClient(),
		MaxRetries: 4,
		UserAgent:  "sky/1.0",
		zoneCache:  make(map[string]string),
	}, nil
}

func defaultHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 16
	return &http.Client{
		Transport: transport,
		Timeout:   120 * time.Second,
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Client) baseURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return DefaultBaseURL
}

func (c *Client) maxRetries() int {
	if c.MaxRetries > 0 {
		return c.MaxRetries
	}
	return 4
}

// ResolveAccountID returns the configured AccountID or auto-discovers it via
// GET /accounts when the credentials have access to a single Cloudflare account.
func (c *Client) ResolveAccountID(ctx context.Context) (string, error) {
	c.mu.Lock()
	existing := c.AccountID
	c.mu.Unlock()
	if existing != "" {
		return existing, nil
	}

	var accounts []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/accounts?per_page=50", nil, &accounts, nil); err != nil {
		return "", fmt.Errorf("auto-discover Cloudflare account ID (set CLOUDFLARE_ACCOUNT_ID to avoid this call): %w", err)
	}
	if len(accounts) == 0 {
		return "", errors.New("no Cloudflare accounts accessible with current credentials; set CLOUDFLARE_ACCOUNT_ID")
	}
	if len(accounts) > 1 {
		names := make([]string, 0, len(accounts))
		for _, a := range accounts {
			names = append(names, fmt.Sprintf("%s (%s)", a.Name, a.ID))
		}
		return "", fmt.Errorf("multiple Cloudflare accounts found (%s); set CLOUDFLARE_ACCOUNT_ID", strings.Join(names, ", "))
	}

	c.mu.Lock()
	c.AccountID = accounts[0].ID
	c.mu.Unlock()
	return accounts[0].ID, nil
}

// TokenVerifyResult is returned by GET /user/tokens/verify.
type TokenVerifyResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// VerifyToken checks whether the current API token is active.
func (c *Client) VerifyToken(ctx context.Context) (*TokenVerifyResult, error) {
	if c.APIToken == "" {
		return nil, errors.New("token verification requires CLOUDFLARE_API_TOKEN")
	}
	var res TokenVerifyResult
	if err := c.doJSON(ctx, http.MethodGet, "/user/tokens/verify", nil, &res, nil); err != nil {
		return nil, err
	}
	return &res, nil
}

// GetAccountSubdomain returns the account's workers.dev subdomain prefix (e.g. "my-acct").
func (c *Client) GetAccountSubdomain(ctx context.Context) (string, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return "", err
	}
	var res struct {
		Subdomain string `json:"subdomain"`
	}
	path := fmt.Sprintf("/accounts/%s/workers/subdomain", url.PathEscape(accountID))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res, nil); err != nil {
		return "", err
	}
	return res.Subdomain, nil
}

func (c *Client) applyAuth(req *http.Request, customBearer string) {
	if customBearer != "" {
		req.Header.Set("Authorization", "Bearer "+customBearer)
		return
	}
	if c.APIToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIToken)
		return
	}
	if c.APIKey != "" && c.APIEmail != "" {
		req.Header.Set("X-Auth-Key", c.APIKey)
		req.Header.Set("X-Auth-Email", c.APIEmail)
	}
}

func (c *Client) doJSON(ctx context.Context, method, apiPath string, body any, out any, headers map[string]string) error {
	var rawBody []byte
	if body != nil {
		var err error
		rawBody, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request body: %w", err)
		}
	}
	ct := ""
	if rawBody != nil {
		ct = "application/json"
	}
	return c.doRequest(ctx, method, apiPath, ct, rawBody, "", headers, out)
}

func (c *Client) doRequest(
	ctx context.Context,
	method, apiPath, contentType string,
	body []byte,
	customBearer string,
	headers map[string]string,
	out any,
) error {
	fullURL := c.baseURL() + apiPath
	attempts := c.maxRetries()
	var lastErr error

	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			if err := sleepWithContext(ctx, backoffDelay(attempt, 0)); err != nil {
				return err
			}
		}

		var bodyReader io.Reader
		if body != nil {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return err
		}
		c.applyAuth(req, customBearer)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if c.UserAgent != "" {
			req.Header.Set("User-Agent", c.UserAgent)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		resp, err := c.httpClient().Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}

		respBytes, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		if shouldRetryStatus(resp.StatusCode) && attempt+1 < attempts {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			lastErr = &RequestError{
				Method:     method,
				Path:       apiPath,
				StatusCode: resp.StatusCode,
				RawBody:    string(respBytes),
			}
			if retryAfter > 0 {
				if err := sleepWithContext(ctx, retryAfter); err != nil {
					return err
				}
			}
			continue
		}

		var env apiEnvelope
		if jsonErr := json.Unmarshal(respBytes, &env); jsonErr == nil && (len(env.Errors) > 0 || env.Success || resp.StatusCode < 500) {
			if resp.StatusCode >= 400 || !env.Success {
				return &RequestError{
					Method:     method,
					Path:       apiPath,
					StatusCode: resp.StatusCode,
					Errors:     env.Errors,
					RawBody:    string(respBytes),
				}
			}
			if out != nil && len(env.Result) > 0 && string(env.Result) != "null" {
				if err := json.Unmarshal(env.Result, out); err != nil {
					return fmt.Errorf("decode cloudflare %s %s result: %w", method, apiPath, err)
				}
			}
			return nil
		}

		if resp.StatusCode >= 400 {
			return &RequestError{
				Method:     method,
				Path:       apiPath,
				StatusCode: resp.StatusCode,
				RawBody:    string(respBytes),
			}
		}
		return nil
	}

	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("cloudflare %s %s failed after %d attempts", method, apiPath, attempts)
}

func shouldRetryStatus(code int) bool {
	return code == http.StatusTooManyRequests ||
		code == http.StatusInternalServerError ||
		code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

func parseRetryAfter(header string) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if secs, err := strconv.Atoi(header); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(header); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func backoffDelay(attempt int, minDelay time.Duration) time.Duration {
	d := time.Duration(math.Pow(2, float64(attempt-1))) * 300 * time.Millisecond
	if d > 5*time.Second {
		d = 5 * time.Second
	}
	if minDelay > d {
		return minDelay
	}
	return d
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
