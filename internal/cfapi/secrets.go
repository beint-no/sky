package cfapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// SecretInfo describes a Worker secret returned by Cloudflare (values are never returned).
type SecretInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// ListSecrets lists all secret bindings currently set on scriptName.
func (c *Client) ListSecrets(ctx context.Context, scriptName string) ([]SecretInfo, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/secrets",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	var out []SecretInfo
	if err := c.doJSON(ctx, http.MethodGet, apiPath, nil, &out, nil); err != nil {
		return nil, fmt.Errorf("list secrets for %q: %w", scriptName, err)
	}
	return out, nil
}

// PutSecret creates or updates a single secret_text binding on scriptName.
func (c *Client) PutSecret(ctx context.Context, scriptName, name, value string) error {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return err
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/secrets",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	if err := c.doJSON(ctx, http.MethodPut, apiPath, map[string]string{
		"name": name,
		"text": value,
		"type": "secret_text",
	}, nil, nil); err != nil {
		return fmt.Errorf("put secret %q on %q: %w", name, scriptName, err)
	}
	return nil
}

// DeleteSecret removes a single secret binding from scriptName.
func (c *Client) DeleteSecret(ctx context.Context, scriptName, name string) error {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return err
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/secrets/%s",
		url.PathEscape(accountID), url.PathEscape(scriptName), url.PathEscape(name))
	if err := c.doJSON(ctx, http.MethodDelete, apiPath, nil, nil, nil); err != nil {
		return fmt.Errorf("delete secret %q from %q: %w", name, scriptName, err)
	}
	return nil
}
