package config

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// StripJSONC converts JSONC (JSON with // line comments, /* */ block comments,
// and trailing commas before } or ]) into strict RFC 8259 JSON without touching
// string literal contents (so URLs like "https://..." are preserved verbatim).
func StripJSONC(input []byte) []byte {
	// Pass 1: strip // and /* */ comments outside strings.
	noComments := make([]byte, 0, len(input))
	inString := false
	for i := 0; i < len(input); {
		c := input[i]
		if inString {
			noComments = append(noComments, c)
			if c == '\\' && i+1 < len(input) {
				i++
				noComments = append(noComments, input[i])
			} else if c == '"' {
				inString = false
			}
			i++
			continue
		}
		if c == '"' {
			inString = true
			noComments = append(noComments, c)
			i++
			continue
		}
		if c == '/' && i+1 < len(input) {
			next := input[i+1]
			if next == '/' {
				i += 2
				for i < len(input) && input[i] != '\n' {
					i++
				}
				continue
			}
			if next == '*' {
				i += 2
				for i+1 < len(input) && !(input[i] == '*' && input[i+1] == '/') {
					if input[i] == '\n' {
						noComments = append(noComments, '\n')
					}
					i++
				}
				if i+1 < len(input) {
					i += 2
				}
				continue
			}
		}
		noComments = append(noComments, c)
		i++
	}

	// Pass 2: strip trailing commas before } or ] outside strings.
	out := make([]byte, 0, len(noComments))
	inString = false
	for i := 0; i < len(noComments); i++ {
		c := noComments[i]
		if inString {
			out = append(out, c)
			if c == '\\' && i+1 < len(noComments) {
				i++
				out = append(out, noComments[i])
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(noComments) && isJSONWhitespace(noComments[j]) {
				j++
			}
			if j < len(noComments) && (noComments[j] == '}' || noComments[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func isJSONWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

type rawWranglerConfig struct {
	Name               string                    `json:"name"`
	AccountID          string                    `json:"account_id"`
	Main               string                    `json:"main"`
	CompatibilityDate  string                    `json:"compatibility_date"`
	CompatibilityFlags []string                  `json:"compatibility_flags"`
	WorkersDev         *bool                     `json:"workers_dev"`
	PreviewURLs        *bool                     `json:"preview_urls"`
	KeepVars           *bool                     `json:"keep_vars"`
	NoBundle           *bool                     `json:"no_bundle"`
	Minify             *bool                     `json:"minify"`
	Assets             *AssetsConfig             `json:"assets"`
	Route              json.RawMessage           `json:"route"`
	Routes             []json.RawMessage         `json:"routes"`
	Triggers           *rawWranglerTriggers      `json:"triggers"`
	Vars               map[string]any            `json:"vars"`
	D1Databases        []D1Binding               `json:"d1_databases"`
	R2Buckets          []R2Binding               `json:"r2_buckets"`
	KVNamespaces       []KVBinding               `json:"kv_namespaces"`
	DurableObjects     *rawWranglerDOs           `json:"durable_objects"`
	SendEmail          []SendEmailBinding        `json:"send_email"`
	RateLimits         []RateLimitBinding        `json:"ratelimits"`
	Services           []ServiceBinding          `json:"services"`
	Images             *ImagesBinding            `json:"images"`
	Migrations         []MigrationConfig         `json:"migrations"`
	Exports            map[string]ExportConfig   `json:"exports"`
	Observability      *ObservabilityConfig      `json:"observability"`
	Placement          *PlacementConfig          `json:"placement"`
	Limits             *LimitsConfig             `json:"limits"`
	Build              *BuildConfig              `json:"build"`
	Env                map[string]rawWranglerConfig `json:"env"`
}

type rawWranglerTriggers struct {
	Crons []string `json:"crons"`
}

type rawWranglerDOs struct {
	Bindings []DurableObjectBinding `json:"bindings"`
}

type rawRouteObject struct {
	Pattern      string `json:"pattern"`
	ZoneName     string `json:"zone_name"`
	ZoneID       string `json:"zone_id"`
	CustomDomain bool   `json:"custom_domain"`
}

func loadJSONC(path string, opts LoadOptions) (*WorkerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseWranglerJSONC(data, opts)
}

// ParseWranglerJSONC parses a wrangler.jsonc or wrangler.json document.
func ParseWranglerJSONC(data []byte, opts LoadOptions) (*WorkerConfig, error) {
	clean := StripJSONC(data)
	var raw rawWranglerConfig
	if err := json.Unmarshal(clean, &raw); err != nil {
		return nil, fmt.Errorf("parse wrangler jsonc: %w", err)
	}
	if opts.Env != "" {
		envCfg, ok := raw.Env[opts.Env]
		if !ok {
			return nil, fmt.Errorf("environment %q not found in wrangler config", opts.Env)
		}
		raw = mergeWranglerEnv(raw, envCfg, opts.Env)
	}
	return convertRawWrangler(&raw)
}

func mergeWranglerEnv(base, ov rawWranglerConfig, envName string) rawWranglerConfig {
	out := base
	if ov.Name != "" {
		out.Name = ov.Name
	} else if base.Name != "" {
		out.Name = base.Name + "-" + envName
	}
	if ov.AccountID != "" {
		out.AccountID = ov.AccountID
	}
	if ov.Main != "" {
		out.Main = ov.Main
	}
	if ov.CompatibilityDate != "" {
		out.CompatibilityDate = ov.CompatibilityDate
	}
	if len(ov.CompatibilityFlags) > 0 {
		out.CompatibilityFlags = ov.CompatibilityFlags
	}
	if ov.WorkersDev != nil {
		out.WorkersDev = ov.WorkersDev
	}
	if ov.PreviewURLs != nil {
		out.PreviewURLs = ov.PreviewURLs
	}
	if ov.KeepVars != nil {
		out.KeepVars = ov.KeepVars
	}
	if ov.Assets != nil {
		out.Assets = ov.Assets
	}
	if len(ov.Route) > 0 {
		out.Route = ov.Route
	}
	if len(ov.Routes) > 0 {
		out.Routes = ov.Routes
	}
	if ov.Triggers != nil {
		out.Triggers = ov.Triggers
	}
	if ov.Vars != nil {
		out.Vars = ov.Vars
	}
	if ov.D1Databases != nil {
		out.D1Databases = ov.D1Databases
	}
	if ov.R2Buckets != nil {
		out.R2Buckets = ov.R2Buckets
	}
	if ov.KVNamespaces != nil {
		out.KVNamespaces = ov.KVNamespaces
	}
	if ov.DurableObjects != nil {
		out.DurableObjects = ov.DurableObjects
	}
	if ov.SendEmail != nil {
		out.SendEmail = ov.SendEmail
	}
	if ov.RateLimits != nil {
		out.RateLimits = ov.RateLimits
	}
	if ov.Services != nil {
		out.Services = ov.Services
	}
	if ov.Images != nil {
		out.Images = ov.Images
	}
	if ov.Migrations != nil {
		out.Migrations = ov.Migrations
	}
	if ov.Exports != nil {
		out.Exports = ov.Exports
	}
	if ov.Observability != nil {
		out.Observability = ov.Observability
	}
	if ov.Placement != nil {
		out.Placement = ov.Placement
	}
	if ov.Limits != nil {
		out.Limits = ov.Limits
	}
	if ov.Build != nil {
		out.Build = ov.Build
	}
	return out
}

func convertRawWrangler(raw *rawWranglerConfig) (*WorkerConfig, error) {
	cfg := &WorkerConfig{
		Name:               raw.Name,
		AccountID:          raw.AccountID,
		Main:               raw.Main,
		CompatibilityDate:  raw.CompatibilityDate,
		CompatibilityFlags: slices.Clone(raw.CompatibilityFlags),
		WorkersDev:         raw.WorkersDev,
		PreviewURLs:        raw.PreviewURLs,
		KeepVars:           raw.KeepVars,
		NoBundle:           raw.NoBundle,
		Minify:             raw.Minify,
		Assets:             raw.Assets,
		D1Databases:        raw.D1Databases,
		R2Buckets:          raw.R2Buckets,
		KVNamespaces:       raw.KVNamespaces,
		SendEmail:          raw.SendEmail,
		RateLimits:         raw.RateLimits,
		Services:           raw.Services,
		Images:             raw.Images,
		Migrations:         raw.Migrations,
		Exports:            raw.Exports,
		Observability:      raw.Observability,
		Placement:          raw.Placement,
		Limits:             raw.Limits,
		Build:              raw.Build,
	}

	if raw.DurableObjects != nil {
		cfg.DurableObjects = raw.DurableObjects.Bindings
	}
	if raw.Triggers != nil {
		cfg.Crons = slices.Clone(raw.Triggers.Crons)
	}

	if len(raw.Vars) > 0 {
		for k, v := range raw.Vars {
			if s, ok := v.(string); ok {
				if cfg.Vars == nil {
					cfg.Vars = make(map[string]string)
				}
				cfg.Vars[k] = s
			} else {
				if cfg.JSONVars == nil {
					cfg.JSONVars = make(map[string]any)
				}
				cfg.JSONVars[k] = v
			}
		}
	}

	routeEntries := make([]json.RawMessage, 0, len(raw.Routes)+1)
	if len(raw.Route) > 0 && string(raw.Route) != "null" {
		routeEntries = append(routeEntries, raw.Route)
	}
	routeEntries = append(routeEntries, raw.Routes...)

	for _, entry := range routeEntries {
		trimmed := strings.TrimSpace(string(entry))
		if trimmed == "" || trimmed == "null" {
			continue
		}
		if strings.HasPrefix(trimmed, `"`) {
			var pattern string
			if err := json.Unmarshal(entry, &pattern); err != nil {
				return nil, fmt.Errorf("parse route string: %w", err)
			}
			if pattern != "" {
				cfg.Routes = append(cfg.Routes, RouteConfig{Pattern: pattern})
			}
			continue
		}
		var obj rawRouteObject
		if err := json.Unmarshal(entry, &obj); err != nil {
			return nil, fmt.Errorf("parse route object: %w", err)
		}
		if obj.Pattern == "" {
			continue
		}
		if obj.CustomDomain {
			cfg.Domains = append(cfg.Domains, obj.Pattern)
		} else {
			cfg.Routes = append(cfg.Routes, RouteConfig{
				Pattern:  obj.Pattern,
				ZoneName: obj.ZoneName,
				ZoneID:   obj.ZoneID,
			})
		}
	}

	return cfg, nil
}
