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
func (c *Client) SetSubdomain(ctx context.Context, scriptName string, enabled, previewsEnabled bool) (*SubdomainStatus, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s/subdomain",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	headers := map[string]string{
		"Cloudflare-Workers-Script-Api-Date": "2025-08-01",
	}
	var out SubdomainStatus
	if err := c.doJSON(ctx, http.MethodPost, apiPath, map[string]bool{
		"enabled":          enabled,
		"previews_enabled": previewsEnabled,
	}, &out, headers); err != nil {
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

// CustomDomainRecord represents a Worker Custom Domain attached via PUT /workers/domains.
type CustomDomainRecord struct {
	ID          string `json:"id"`
	Hostname    string `json:"hostname"`
	Service     string `json:"service"`
	Environment string `json:"environment"`
	ZoneID      string `json:"zone_id"`
	ZoneName    string `json:"zone_name"`
}

// SyncCustomDomains idempotently attaches each custom domain to scriptName via
// PUT /accounts/{id}/workers/domains.
func (c *Client) SyncCustomDomains(ctx context.Context, scriptName string, domains []string) ([]CustomDomainRecord, error) {
	if len(domains) == 0 {
		return nil, nil
	}
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/domains", url.PathEscape(accountID))
	records := make([]CustomDomainRecord, 0, len(domains))

	for _, domain := range domains {
		zoneID, err := c.ResolveZoneID(ctx, domain)
		if err != nil {
			return nil, fmt.Errorf("resolve zone for custom domain %q: %w", domain, err)
		}
		var rec CustomDomainRecord
		if err := c.doJSON(ctx, http.MethodPut, apiPath, map[string]string{
			"environment": "production",
			"hostname":    domain,
			"service":     scriptName,
			"zone_id":     zoneID,
		}, &rec, nil); err != nil {
			return nil, fmt.Errorf("sync custom domain %q: %w", domain, err)
		}
		records = append(records, rec)
	}
	return records, nil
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
// PUT /accounts/{id}/workers/scripts/{name}/schedules.
func (c *Client) SyncCrons(ctx context.Context, scriptName string, crons []string) error {
	if len(crons) == 0 {
		return nil
	}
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
