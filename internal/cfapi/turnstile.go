package cfapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// TurnstileWidget represents a Cloudflare Turnstile widget.
type TurnstileWidget struct {
	Sitekey        string   `json:"sitekey"`
	Secret         string   `json:"secret,omitempty"`
	Name           string   `json:"name"`
	Mode           string   `json:"mode"`
	Domains        []string `json:"domains"`
	BotFightMode   *bool    `json:"bot_fight_mode,omitempty"`
	ClearanceLevel string   `json:"clearance_level,omitempty"`
	EphemeralID    *bool    `json:"ephemeral_id,omitempty"`
	Offlabel       *bool    `json:"offlabel,omitempty"`
	Region         string   `json:"region,omitempty"`
}

// GetTurnstileWidget fetches a Turnstile widget (including its secret) by sitekey.
func (c *Client) GetTurnstileWidget(ctx context.Context, sitekey string) (*TurnstileWidget, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}
	apiPath := fmt.Sprintf("/accounts/%s/challenges/widgets/%s",
		url.PathEscape(accountID), url.PathEscape(sitekey))
	var w TurnstileWidget
	if err := c.doJSON(ctx, http.MethodGet, apiPath, nil, &w, nil); err != nil {
		return nil, fmt.Errorf("get turnstile widget %q: %w", sitekey, err)
	}
	return &w, nil
}

// DomainAuthorized reports whether hostname is already authorized by widget.Domains
// (either exact match or subdomain of an authorized domain).
func (w *TurnstileWidget) DomainAuthorized(hostname string) bool {
	host := strings.ToLower(strings.TrimSpace(hostname))
	for _, d := range w.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// EnsureTurnstileDomain ensures domain is authorized on the Turnstile widget
// (and optionally enforces mode="invisible", matching gtm/cf_worker_deploy.py).
// Returns the widget and whether an update API call was made.
func (c *Client) EnsureTurnstileDomain(ctx context.Context, sitekey, domain string, enforceInvisible bool) (*TurnstileWidget, bool, error) {
	host := extractHost(domain)
	if host == "" || !strings.Contains(host, ".") {
		return nil, false, fmt.Errorf("invalid domain %q for Turnstile authorization", domain)
	}

	w, err := c.GetTurnstileWidget(ctx, sitekey)
	if err != nil {
		return nil, false, err
	}

	needDomain := !w.DomainAuthorized(host)
	needMode := enforceInvisible && w.Mode != "invisible"
	if !needDomain && !needMode {
		return w, false, nil
	}

	domains := slices.Clone(w.Domains)
	if needDomain {
		domains = append(domains, host)
	}
	mode := w.Mode
	if enforceInvisible {
		mode = "invisible"
	}

	payload := map[string]any{
		"name":    w.Name,
		"mode":    mode,
		"domains": domains,
	}
	if w.BotFightMode != nil {
		payload["bot_fight_mode"] = *w.BotFightMode
	}
	if w.ClearanceLevel != "" {
		payload["clearance_level"] = w.ClearanceLevel
	}
	if w.EphemeralID != nil {
		payload["ephemeral_id"] = *w.EphemeralID
	}
	if w.Offlabel != nil {
		payload["offlabel"] = *w.Offlabel
	}
	if w.Region != "" {
		payload["region"] = w.Region
	}

	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, false, err
	}
	apiPath := fmt.Sprintf("/accounts/%s/challenges/widgets/%s",
		url.PathEscape(accountID), url.PathEscape(sitekey))
	var updated TurnstileWidget
	if err := c.doJSON(ctx, http.MethodPut, apiPath, payload, &updated, nil); err != nil {
		return nil, false, fmt.Errorf("update turnstile widget %q: %w", sitekey, err)
	}
	return &updated, true, nil
}
