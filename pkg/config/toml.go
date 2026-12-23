package config

import (
	"fmt"
	"os"
	"slices"

	"github.com/BurntSushi/toml"
)

type rawTOMLConfig struct {
	Name               string         `toml:"name"`
	AccountID          string         `toml:"account_id"`
	Main               string         `toml:"main"`
	Entrypoint         string         `toml:"entrypoint"`
	CompatibilityDate  string         `toml:"compatibility_date"`
	CompatibilityFlags []string       `toml:"compatibility_flags"`
	WorkersDev         *bool          `toml:"workers_dev"`
	PreviewURLs        *bool          `toml:"preview_urls"`
	KeepVars           *bool          `toml:"keep_vars"`
	NoBundle           *bool          `toml:"no_bundle"`
	Minify             *bool          `toml:"minify"`
	Domains            []string       `toml:"domains"`
	Crons              []string       `toml:"crons"`
	Secrets            []string       `toml:"secrets"`
	Vars               map[string]any `toml:"vars"`

	Assets *rawTOMLAssets `toml:"assets"`

	Route  any            `toml:"route"`
	Routes []any          `toml:"routes"`
	Triggers *struct {
		Crons []string `toml:"crons"`
	} `toml:"triggers"`

	// Support both sky.toml short names and wrangler.toml names.
	D1          []rawTOMLD1 `toml:"d1"`
	D1Databases []rawTOMLD1 `toml:"d1_databases"`

	R2        []rawTOMLR2 `toml:"r2"`
	R2Buckets []rawTOMLR2 `toml:"r2_buckets"`

	KV           []KVBinding `toml:"kv"`
	KVNamespaces []KVBinding `toml:"kv_namespaces"`

	DurableObjects any `toml:"durable_objects"`

	SendEmail  []rawTOMLSendEmail `toml:"send_email"`
	RateLimits []rawTOMLRateLimit `toml:"ratelimits"`
	Services   []ServiceBinding   `toml:"services"`
	Images     *ImagesBinding     `toml:"images"`

	Migrations []rawTOMLMigration       `toml:"migrations"`
	Exports    map[string]rawTOMLExport `toml:"exports"`

	Observability *rawTOMLObservability `toml:"observability"`
	Placement     *PlacementConfig      `toml:"placement"`
	Limits        *rawTOMLLimits        `toml:"limits"`
	Build         *rawTOMLBuild         `toml:"build"`
}

type rawTOMLAssets struct {
	Directory        string          `toml:"directory"`
	Binding          string          `toml:"binding"`
	HTMLHandling     string          `toml:"html_handling"`
	NotFoundHandling string          `toml:"not_found_handling"`
	BasePath         string          `toml:"base_path"`
	RunWorkerFirst   *RunWorkerFirst `toml:"run_worker_first"`
}

type rawTOMLD1 struct {
	Binding      string `toml:"binding"`
	Name         string `toml:"name"`
	DatabaseName string `toml:"database_name"`
	ID           string `toml:"id"`
	DatabaseID   string `toml:"database_id"`
	Jurisdiction string `toml:"jurisdiction"`
}

type rawTOMLR2 struct {
	Binding      string `toml:"binding"`
	Bucket       string `toml:"bucket"`
	BucketName   string `toml:"bucket_name"`
	Jurisdiction string `toml:"jurisdiction"`
}

type rawTOMLSendEmail struct {
	Binding                     string   `toml:"binding"`
	Name                        string   `toml:"name"`
	DestinationAddress          string   `toml:"destination_address"`
	AllowedDestinationAddresses []string `toml:"allowed_destination_addresses"`
	AllowedSenderAddresses      []string `toml:"allowed_sender_addresses"`
}

type rawTOMLRateLimit struct {
	Binding     string `toml:"binding"`
	Name        string `toml:"name"`
	NamespaceID string `toml:"namespace_id"`
	Namespace   string `toml:"namespace"`
	Limit       int    `toml:"limit"`
	Period      int    `toml:"period"`
	Scope       string `toml:"scope"`
	Simple      *struct {
		Limit  int `toml:"limit"`
		Period int `toml:"period"`
	} `toml:"simple"`
}

type rawTOMLMigration struct {
	Tag                string             `toml:"tag"`
	NewClasses         []string           `toml:"new_classes"`
	NewSQLiteClasses   []string           `toml:"new_sqlite_classes"`
	RenamedClasses     []RenamedClass     `toml:"renamed_classes"`
	DeletedClasses     []string           `toml:"deleted_classes"`
	TransferredClasses []TransferredClass `toml:"transferred_classes"`
}

type rawTOMLExport struct {
	Type    string `toml:"type"`
	Storage string `toml:"storage"`
	State   string `toml:"state"`
}

type rawTOMLObservability struct {
	Enabled          *bool    `toml:"enabled"`
	HeadSamplingRate *float64 `toml:"head_sampling_rate"`
	Logs             *struct {
		Enabled          *bool    `toml:"enabled"`
		HeadSamplingRate *float64 `toml:"head_sampling_rate"`
		InvocationLogs   *bool    `toml:"invocation_logs"`
	} `toml:"logs"`
	Traces *struct {
		Enabled          *bool    `toml:"enabled"`
		HeadSamplingRate *float64 `toml:"head_sampling_rate"`
	} `toml:"traces"`
}

type rawTOMLLimits struct {
	CPUMs int `toml:"cpu_ms"`
}

type rawTOMLBuild struct {
	Command  string        `toml:"command"`
	Cwd      string        `toml:"cwd"`
	WatchDir StringOrSlice `toml:"watch_dir"`
}

func loadTOML(path string, format Format, opts LoadOptions) (*WorkerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseTOML(data, format, opts)
}

// ParseTOML parses a sky.toml or wrangler.toml configuration document.
func ParseTOML(data []byte, format Format, _ LoadOptions) (*WorkerConfig, error) {
	var raw rawTOMLConfig
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", format, err)
	}

	mainScript := raw.Main
	if mainScript == "" {
		mainScript = raw.Entrypoint
	}

	cfg := &WorkerConfig{
		Name:               raw.Name,
		AccountID:          raw.AccountID,
		Main:               mainScript,
		CompatibilityDate:  raw.CompatibilityDate,
		CompatibilityFlags: slices.Clone(raw.CompatibilityFlags),
		WorkersDev:         raw.WorkersDev,
		PreviewURLs:        raw.PreviewURLs,
		KeepVars:           raw.KeepVars,
		NoBundle:           raw.NoBundle,
		Minify:             raw.Minify,
		Domains:            slices.Clone(raw.Domains),
		Crons:              slices.Clone(raw.Crons),
		Secrets:            slices.Clone(raw.Secrets),
		Services:           raw.Services,
		Images:             raw.Images,
		Placement:          raw.Placement,
	}

	if raw.Triggers != nil && len(raw.Triggers.Crons) > 0 {
		cfg.Crons = append(cfg.Crons, raw.Triggers.Crons...)
	}

	if raw.Assets != nil {
		cfg.Assets = &AssetsConfig{
			Directory:        raw.Assets.Directory,
			Binding:          raw.Assets.Binding,
			HTMLHandling:     raw.Assets.HTMLHandling,
			NotFoundHandling: raw.Assets.NotFoundHandling,
			BasePath:         raw.Assets.BasePath,
			RunWorkerFirst:   raw.Assets.RunWorkerFirst,
		}
	}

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

	parseTOMLRoute := func(item any) error {
		switch r := item.(type) {
		case string:
			if r != "" {
				cfg.Routes = append(cfg.Routes, RouteConfig{Pattern: r})
			}
		case map[string]any:
			pattern, _ := r["pattern"].(string)
			zoneName, _ := r["zone_name"].(string)
			if zoneName == "" {
				zoneName, _ = r["zone"].(string)
			}
			zoneID, _ := r["zone_id"].(string)
			customDomain, _ := r["custom_domain"].(bool)
			if pattern == "" {
				return nil
			}
			if customDomain {
				cfg.Domains = append(cfg.Domains, pattern)
			} else {
				cfg.Routes = append(cfg.Routes, RouteConfig{
					Pattern:  pattern,
					ZoneName: zoneName,
					ZoneID:   zoneID,
				})
			}
		default:
			return fmt.Errorf("invalid route entry of type %T", item)
		}
		return nil
	}
	if raw.Route != nil {
		if err := parseTOMLRoute(raw.Route); err != nil {
			return nil, err
		}
	}
	for _, r := range raw.Routes {
		if err := parseTOMLRoute(r); err != nil {
			return nil, err
		}
	}

	for _, d := range append(raw.D1, raw.D1Databases...) {
		dbName := d.DatabaseName
		if dbName == "" {
			dbName = d.Name
		}
		dbID := d.DatabaseID
		if dbID == "" {
			dbID = d.ID
		}
		cfg.D1Databases = append(cfg.D1Databases, D1Binding{
			Binding:      d.Binding,
			DatabaseName: dbName,
			DatabaseID:   dbID,
			Jurisdiction: d.Jurisdiction,
		})
	}

	for _, r := range append(raw.R2, raw.R2Buckets...) {
		bucket := r.BucketName
		if bucket == "" {
			bucket = r.Bucket
		}
		cfg.R2Buckets = append(cfg.R2Buckets, R2Binding{
			Binding:      r.Binding,
			BucketName:   bucket,
			Jurisdiction: r.Jurisdiction,
		})
	}

	cfg.KVNamespaces = append(cfg.KVNamespaces, raw.KV...)
	cfg.KVNamespaces = append(cfg.KVNamespaces, raw.KVNamespaces...)

	if raw.DurableObjects != nil {
		appendDO := func(m map[string]any) {
			name, _ := m["name"].(string)
			if name == "" {
				name, _ = m["binding"].(string)
			}
			className, _ := m["class_name"].(string)
			scriptName, _ := m["script_name"].(string)
			envName, _ := m["environment"].(string)
			if name != "" && className != "" {
				cfg.DurableObjects = append(cfg.DurableObjects, DurableObjectBinding{
					Name:        name,
					ClassName:   className,
					ScriptName:  scriptName,
					Environment: envName,
				})
			}
		}
		switch dos := raw.DurableObjects.(type) {
		case []map[string]any:
			for _, m := range dos {
				appendDO(m)
			}
		case []any:
			for _, item := range dos {
				if m, ok := item.(map[string]any); ok {
					appendDO(m)
				}
			}
		case map[string]any:
			if bindings, ok := dos["bindings"].([]any); ok {
				for _, item := range bindings {
					if m, ok := item.(map[string]any); ok {
						appendDO(m)
					}
				}
			}
		}
	}

	for _, s := range raw.SendEmail {
		name := s.Name
		if name == "" {
			name = s.Binding
		}
		cfg.SendEmail = append(cfg.SendEmail, SendEmailBinding{
			Name:                        name,
			DestinationAddress:          s.DestinationAddress,
			AllowedDestinationAddresses: s.AllowedDestinationAddresses,
			AllowedSenderAddresses:      s.AllowedSenderAddresses,
		})
	}

	for _, rl := range raw.RateLimits {
		name := rl.Name
		if name == "" {
			name = rl.Binding
		}
		nsID := rl.NamespaceID
		if nsID == "" {
			nsID = rl.Namespace
		}
		simple := RateLimitSimple{Limit: rl.Limit, Period: rl.Period}
		if rl.Simple != nil {
			simple.Limit = rl.Simple.Limit
			simple.Period = rl.Simple.Period
		}
		cfg.RateLimits = append(cfg.RateLimits, RateLimitBinding{
			Name:        name,
			NamespaceID: nsID,
			Simple:      simple,
			Scope:       rl.Scope,
		})
	}

	for _, m := range raw.Migrations {
		cfg.Migrations = append(cfg.Migrations, MigrationConfig{
			Tag:                m.Tag,
			NewClasses:         m.NewClasses,
			NewSQLiteClasses:   m.NewSQLiteClasses,
			RenamedClasses:     m.RenamedClasses,
			DeletedClasses:     m.DeletedClasses,
			TransferredClasses: m.TransferredClasses,
		})
	}

	if len(raw.Exports) > 0 {
		cfg.Exports = make(map[string]ExportConfig, len(raw.Exports))
		for k, v := range raw.Exports {
			expType := v.Type
			if expType == "" {
				expType = "durable-object"
			}
			cfg.Exports[k] = ExportConfig{
				Type:    expType,
				Storage: v.Storage,
				State:   v.State,
			}
		}
	}

	if raw.Observability != nil {
		obs := &ObservabilityConfig{
			Enabled:          raw.Observability.Enabled,
			HeadSamplingRate: raw.Observability.HeadSamplingRate,
		}
		if raw.Observability.Logs != nil {
			obs.Logs = &ObservabilityLogs{
				Enabled:          raw.Observability.Logs.Enabled,
				HeadSamplingRate: raw.Observability.Logs.HeadSamplingRate,
				InvocationLogs:   raw.Observability.Logs.InvocationLogs,
			}
		}
		if raw.Observability.Traces != nil {
			obs.Traces = &ObservabilityTraces{
				Enabled:          raw.Observability.Traces.Enabled,
				HeadSamplingRate: raw.Observability.Traces.HeadSamplingRate,
			}
		}
		cfg.Observability = obs
	}

	if raw.Limits != nil {
		cfg.Limits = &LimitsConfig{CPUMs: raw.Limits.CPUMs}
	}
	if raw.Build != nil {
		cfg.Build = &BuildConfig{
			Command:  raw.Build.Command,
			Cwd:      raw.Build.Cwd,
			WatchDir: raw.Build.WatchDir,
		}
	}

	return cfg, nil
}
