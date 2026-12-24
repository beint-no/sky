package cfapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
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
	Success bool           `json:"success"`
	Errors  []APIError     `json:"errors"`
	Result  jsontext.Value `json:"result"`
}

// Client talks directly to Cloudflare's REST API v4 with zero Node/wrangler dependency.
type Client struct {
	BaseURL    string
	APIToken   string
	AccountID  string
	HTTPClient *http.Client
	MaxRetries int
	UserAgent  string

	mu        sync.Mutex
	zoneCache map[string]string
}

// NewFromEnv constructs a Client from CLOUDFLARE_API_TOKEN and, unless the
// account is given, CLOUDFLARE_ACCOUNT_ID.
func NewFromEnv(accountIDOverride string) (*Client, error) {
	token := strings.TrimSpace(os.Getenv("CLOUDFLARE_API_TOKEN"))
	accountID := strings.TrimSpace(accountIDOverride)
	if accountID == "" {
		accountID = strings.TrimSpace(os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	}

	if token == "" {
		return nil, errors.New("missing Cloudflare credentials: set CLOUDFLARE_API_TOKEN")
	}

	baseURL := strings.TrimSpace(os.Getenv("CLOUDFLARE_API_BASE_URL"))
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}

	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIToken:   token,
		AccountID:  accountID,
		HTTPClient: defaultHTTPClient(),
		MaxRetries: 4,
		UserAgent:  "sky",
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
	attempts := c.maxRetries()
	var lastErr error
	var wait time.Duration

	for attempt := range attempts {
		if attempt > 0 {
			if err := sleepWithContext(ctx, max(wait, backoffDelay(attempt))); err != nil {
				return err
			}
			wait = 0
		}

		req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+apiPath, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+cmp.Or(customBearer, c.APIToken))
		req.Header.Set("User-Agent", c.UserAgent)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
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
		respBytes, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}

		var env apiEnvelope
		parseErr := json.Unmarshal(respBytes, &env)
		if parseErr == nil && env.Success && resp.StatusCode < 400 {
			if out == nil || env.Result == nil {
				return nil
			}
			if err := json.Unmarshal(env.Result, out); err != nil {
				return fmt.Errorf("decode cloudflare %s %s result: %w", method, apiPath, err)
			}
			return nil
		}
		lastErr = &RequestError{
			Method:     method,
			Path:       apiPath,
			StatusCode: resp.StatusCode,
			Errors:     env.Errors,
			RawBody:    string(respBytes),
		}
		if !shouldRetryStatus(resp.StatusCode) {
			return lastErr
		}
		wait = parseRetryAfter(resp.Header.Get("Retry-After"))
	}
	return lastErr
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

func backoffDelay(attempt int) time.Duration {
	return min(300*time.Millisecond<<(attempt-1), 5*time.Second)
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
