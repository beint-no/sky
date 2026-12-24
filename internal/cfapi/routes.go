package cfapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/beint-no/sky/pkg/config"
)

// SubdomainStatus is returned by POST /accounts/{id}/workers/scripts/{name}/subdomain.
type SubdomainStatus struct {
	Enabled         bool `json:"enabled"`
	PreviewsEnabled bool `json:"previews_enabled"`
}

// SetSubdomain updates a Worker's workers.dev and preview URL availability.
// A nil previewsEnabled leaves the choice to Cloudflare's default.
func (c *Client) SetSubdomain(ctx context.Context, scriptName string, enabled bool, previewsEnabled *bool) (*SubdomainStatus, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/subdomain",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	headers := map[string]string{
		"Cloudflare-Workers-Script-Api-Date": "2025-08-01",
	}
	body := map[string]bool{"enabled": enabled}
	if previewsEnabled != nil {
		body["previews_enabled"] = *previewsEnabled
	}
	var out SubdomainStatus
	if err := c.doJSON(ctx, http.MethodPost, apiPath, body, &out, headers); err != nil {
		return nil, fmt.Errorf("update subdomain for %q: %w", scriptName, err)
	}
	return &out, nil
}

// ResolveZoneID finds the Cloudflare Zone ID for a domain or route pattern by
// walking parent labels (e.g. "app.eteo.no" -> "eteo.no") and caching results.
func (c *Client) ResolveZoneID(ctx context.Context, hostnameOrPattern string) (string, error) {
	host := extractHost(hostnameOrPattern)
	if host == "" {
		return "", fmt.Errorf("cannot extract hostname from %q", hostnameOrPattern)
	}

	c.mu.Lock()
	if cached, ok := c.zoneCache[host]; ok {
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()

	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("invalid hostname %q for Cloudflare zone lookup", host)
	}

	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return "", err
	}

	for i := 0; i <= len(labels)-2; i++ {
		cand := strings.Join(labels[i:], ".")
		c.mu.Lock()
		if cached, ok := c.zoneCache[cand]; ok {
			c.zoneCache[host] = cached
			c.mu.Unlock()
			return cached, nil
		}
		c.mu.Unlock()

		var zones []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		q := url.Values{}
		q.Set("name", cand)
		q.Set("account.id", accountID)
		if err := c.doJSON(ctx, http.MethodGet, "/zones?"+q.Encode(), nil, &zones, nil); err != nil {
			return "", fmt.Errorf("lookup Cloudflare zone %q: %w", cand, err)
		}
		if len(zones) > 0 {
			id := zones[0].ID
			c.mu.Lock()
			if c.zoneCache == nil {
				c.zoneCache = make(map[string]string)
			}
			c.zoneCache[cand] = id
			c.zoneCache[host] = id
			c.mu.Unlock()
			return id, nil
		}
	}

	return "", fmt.Errorf("no Cloudflare zone found for %q in account %s", host, accountID)
}

func extractHost(input string) string {
	s := strings.TrimSpace(input)
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(s, "*.")
	s = strings.TrimSuffix(s, ".")
	return strings.ToLower(s)
}

// SyncCustomDomains makes domains the Worker's complete set of Custom Domains,
// detaching any that are no longer configured.
func (c *Client) SyncCustomDomains(ctx context.Context, scriptName string, domains []string) error {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return err
	}
	origins := make([]map[string]string, 0, len(domains))
	for _, domain := range domains {
		origins = append(origins, map[string]string{"hostname": domain})
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/domains/records",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	if err := c.doJSON(ctx, http.MethodPut, apiPath, map[string]any{
		"override_scope":               true,
		"override_existing_origin":     true,
		"override_existing_dns_record": true,
		"origins":                      origins,
	}, nil, nil); err != nil {
		return fmt.Errorf("sync custom domains %s: %w", strings.Join(domains, ", "), err)
	}
	return nil
}

// SyncRoutes idempotently ensures every Cloudflare Zone Route in routes points
// to scriptName via /zones/{zone_id}/workers/routes.
func (c *Client) SyncRoutes(ctx context.Context, scriptName string, routes []config.RouteConfig) ([]string, error) {
	if len(routes) == 0 {
		return nil, nil
	}

	type existingRoute struct {
		ID      string `json:"id"`
		Pattern string `json:"pattern"`
		Script  string `json:"script"`
	}
	zoneRoutes := make(map[string]map[string]string) // zoneID -> pattern -> script
	var synced []string

	for _, r := range routes {
		zoneID := r.ZoneID
		if zoneID == "" {
			lookup := r.ZoneName
			if lookup == "" {
				lookup = r.Pattern
			}
			var err error
			zoneID, err = c.ResolveZoneID(ctx, lookup)
			if err != nil {
				return nil, fmt.Errorf("resolve zone for route %q: %w", r.Pattern, err)
			}
		}

		existingMap, loaded := zoneRoutes[zoneID]
		if !loaded {
			var list []existingRoute
			listPath := fmt.Sprintf("/zones/%s/workers/routes", url.PathEscape(zoneID))
			if err := c.doJSON(ctx, http.MethodGet, listPath, nil, &list, nil); err != nil {
				return nil, fmt.Errorf("list routes for zone %s: %w", zoneID, err)
			}
			existingMap = make(map[string]string, len(list))
			for _, item := range list {
				existingMap[item.Pattern] = item.Script
			}
			zoneRoutes[zoneID] = existingMap
		}

		if owner, exists := existingMap[r.Pattern]; exists {
			if owner == scriptName {
				synced = append(synced, r.Pattern)
				continue
			}
			if owner != "" {
				return nil, fmt.Errorf("route %q is already assigned to another worker %q", r.Pattern, owner)
			}
		}

		createPath := fmt.Sprintf("/zones/%s/workers/routes", url.PathEscape(zoneID))
		if err := c.doJSON(ctx, http.MethodPost, createPath, map[string]string{
			"pattern": r.Pattern,
			"script":  scriptName,
		}, nil, nil); err != nil {
			return nil, fmt.Errorf("create route %q: %w", r.Pattern, err)
		}
		existingMap[r.Pattern] = scriptName
		synced = append(synced, r.Pattern)
	}
	return synced, nil
}

// SyncCrons updates a Worker's cron triggers via
// PUT /accounts/{id}/workers/scripts/{name}/schedules. An empty list removes them all.
func (c *Client) SyncCrons(ctx context.Context, scriptName string, crons []string) error {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return err
	}
	items := make([]map[string]string, 0, len(crons))
	for _, expr := range crons {
		items = append(items, map[string]string{"cron": expr})
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/schedules",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	if err := c.doJSON(ctx, http.MethodPut, apiPath, items, nil, nil); err != nil {
		return fmt.Errorf("sync cron triggers for %q: %w", scriptName, err)
	}
	return nil
}
