package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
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

// rawConfig is Wrangler's schema plus the domains shorthand, shared by TOML and JSONC.
type rawConfig struct {
	Schema             string                  `json:"$schema"`
	Dev                json.RawMessage         `json:"dev"` // Local development only.
	Name               string                  `json:"name"`
	AccountID          string                  `json:"account_id"`
	Main               string                  `json:"main"`
	CompatibilityDate  string                  `json:"compatibility_date"`
	CompatibilityFlags []string                `json:"compatibility_flags"`
	WorkersDev         *bool                   `json:"workers_dev"`
	PreviewURLs        *bool                   `json:"preview_urls"`
	KeepVars           *bool                   `json:"keep_vars"`
	NoBundle           *bool                   `json:"no_bundle"`
	Minify             *bool                   `json:"minify"`
	Build              *rawBuild               `json:"build"`
	Assets             *AssetsConfig           `json:"assets"`
	Domains            []string                `json:"domains"`
	Route              json.RawMessage         `json:"route"`
	Routes             []json.RawMessage       `json:"routes"`
	Triggers           *rawTriggers            `json:"triggers"`
	Vars               map[string]any          `json:"vars"`
	Secrets            *rawSecrets             `json:"secrets"`
	D1Databases        []D1Binding             `json:"d1_databases"`
	R2Buckets          []R2Binding             `json:"r2_buckets"`
	KVNamespaces       []KVBinding             `json:"kv_namespaces"`
	DurableObjects     *rawDurableObjects      `json:"durable_objects"`
	SendEmail          []SendEmailBinding      `json:"send_email"`
	RateLimits         []RateLimitBinding      `json:"ratelimits"`
	Services           []ServiceBinding        `json:"services"`
	Images             *ImagesBinding          `json:"images"`
	Migrations         []MigrationConfig       `json:"migrations"`
	Exports            map[string]ExportConfig `json:"exports"`
	Observability      *ObservabilityConfig    `json:"observability"`
	Placement          *PlacementConfig        `json:"placement"`
	Limits             *LimitsConfig           `json:"limits"`
}

type rawBuild struct {
	Command  string          `json:"command"`
	WatchDir json.RawMessage `json:"watch_dir"` // Local development only.
}

type rawTriggers struct {
	Crons []string `json:"crons"`
}

type rawSecrets struct {
	Required []string `json:"required"`
}

type rawDurableObjects struct {
	Bindings []DurableObjectBinding `json:"bindings"`
}

type rawRouteObject struct {
	Pattern      string `json:"pattern"`
	ZoneName     string `json:"zone_name"`
	ZoneID       string `json:"zone_id"`
	CustomDomain bool   `json:"custom_domain"`
}

// ParseTOML parses a sky.toml or wrangler.toml document.
func ParseTOML(data []byte) (*WorkerConfig, error) {
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return parse(encoded)
}

// ParseJSONC parses a wrangler.jsonc or wrangler.json document.
func ParseJSONC(data []byte) (*WorkerConfig, error) {
	return parse(StripJSONC(data))
}

func parse(data []byte) (*WorkerConfig, error) {
	var raw rawConfig
	if err := decodeStrict(data, &raw); err != nil {
		return nil, err
	}
	return convert(&raw)
}

// decodeStrict rejects unknown fields and keeps the exact digits of numeric vars.
func decodeStrict(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after the configuration object")
	}
	return nil
}

func convert(raw *rawConfig) (*WorkerConfig, error) {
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
		Domains:            slices.Clone(raw.Domains),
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
	}

	if raw.Build != nil {
		cfg.BuildCommand = raw.Build.Command
	}
	if raw.DurableObjects != nil {
		cfg.DurableObjects = raw.DurableObjects.Bindings
	}
	if raw.Triggers != nil {
		cfg.Crons = raw.Triggers.Crons // An explicit empty list removes all schedules.
	}
	if raw.Secrets != nil {
		cfg.Secrets = raw.Secrets.Required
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
		if err := decodeStrict(entry, &obj); err != nil {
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
