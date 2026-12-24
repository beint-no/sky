package config

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"

	"github.com/BurntSushi/toml"
)

// stripJSONC blanks out comments and trailing commas, which keeps the byte
// offsets in later JSON errors correct.
func stripJSONC(input []byte) []byte {
	out := bytes.Clone(input)
	comma := -1 // The last comma, until a value follows it.
	for i := 0; i < len(out); i++ {
		switch c := out[i]; {
		case c == '"':
			comma = -1
			for i++; i < len(out) && out[i] != '"'; i++ {
				if out[i] == '\\' {
					i++
				}
			}
		case bytes.HasPrefix(out[i:], []byte("//")):
			for ; i < len(out) && out[i] != '\n'; i++ {
				out[i] = ' '
			}
		case bytes.HasPrefix(out[i:], []byte("/*")):
			end := len(out)
			if n := bytes.Index(out[i+2:], []byte("*/")); n >= 0 {
				end = i + 2 + n + 2
			}
			for ; i < end; i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
			i--
		case c == ',':
			comma = i
		case c == '}' || c == ']':
			if comma >= 0 {
				out[comma] = ' '
			}
			comma = -1
		case c != ' ' && c != '\t' && c != '\r' && c != '\n':
			comma = -1
		}
	}
	return out
}

// rawConfig is Wrangler's schema plus the domains shorthand, shared by TOML and JSONC.
type rawConfig struct {
	Schema             string                    `json:"$schema"`
	Dev                jsontext.Value            `json:"dev"` // Local development only.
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
	Build              *rawBuild                 `json:"build"`
	Assets             *AssetsConfig             `json:"assets"`
	Domains            []string                  `json:"domains"`
	Route              jsontext.Value            `json:"route"`
	Routes             []jsontext.Value          `json:"routes"`
	Triggers           *rawTriggers              `json:"triggers"`
	Vars               map[string]jsontext.Value `json:"vars"`
	Secrets            *rawSecrets               `json:"secrets"`
	D1Databases        []D1Binding               `json:"d1_databases"`
	R2Buckets          []R2Binding               `json:"r2_buckets"`
	KVNamespaces       []KVBinding               `json:"kv_namespaces"`
	DurableObjects     *rawDurableObjects        `json:"durable_objects"`
	SendEmail          []SendEmailBinding        `json:"send_email"`
	RateLimits         []RateLimitBinding        `json:"ratelimits"`
	Services           []ServiceBinding          `json:"services"`
	Images             *ImagesBinding            `json:"images"`
	Migrations         []MigrationConfig         `json:"migrations"`
	Exports            map[string]ExportConfig   `json:"exports"`
	Observability      *ObservabilityConfig      `json:"observability"`
	Placement          *PlacementConfig          `json:"placement"`
	Limits             *LimitsConfig             `json:"limits"`
}

type rawBuild struct {
	Command  string         `json:"command"`
	WatchDir jsontext.Value `json:"watch_dir"` // Local development only.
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

func parseTOML(data []byte) (*WorkerConfig, error) {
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

func parseJSONC(data []byte) (*WorkerConfig, error) {
	return parse(stripJSONC(data))
}

func parse(data []byte) (*WorkerConfig, error) {
	var raw rawConfig
	if err := decodeStrict(data, &raw); err != nil {
		return nil, err
	}
	return convert(&raw)
}

func decodeStrict(data []byte, out any) error {
	err := json.Unmarshal(data, out, json.RejectUnknownMembers(true))
	if semantic, ok := errors.AsType[*json.SemanticError](err); ok && errors.Is(err, json.ErrUnknownName) {
		return fmt.Errorf("unsupported setting %s", semantic.JSONPointer)
	}
	return err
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

	for k, v := range raw.Vars {
		if v.Kind() != '"' {
			if cfg.JSONVars == nil {
				cfg.JSONVars = make(map[string]jsontext.Value)
			}
			cfg.JSONVars[k] = v
			continue
		}
		if cfg.Vars == nil {
			cfg.Vars = make(map[string]string)
		}
		var text string
		if err := json.Unmarshal(v, &text); err != nil {
			return nil, fmt.Errorf("vars.%s: %w", k, err)
		}
		cfg.Vars[k] = text
	}

	routes := raw.Routes
	if raw.Route != nil {
		routes = append([]jsontext.Value{raw.Route}, routes...)
	}
	for _, entry := range routes {
		var route rawRouteObject
		var err error
		if entry.Kind() == '"' {
			err = json.Unmarshal(entry, &route.Pattern)
		} else {
			err = decodeStrict(entry, &route)
		}
		if err != nil {
			return nil, fmt.Errorf("routes: %w", err)
		}
		switch {
		case route.Pattern == "":
			return nil, errors.New("routes: a route has no pattern")
		case route.CustomDomain:
			cfg.Domains = append(cfg.Domains, route.Pattern)
		default:
			cfg.Routes = append(cfg.Routes, RouteConfig{Pattern: route.Pattern, ZoneName: route.ZoneName, ZoneID: route.ZoneID})
		}
	}
	return cfg, nil
}
