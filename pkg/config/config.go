package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Format identifies the configuration file format detected or loaded.
type Format string

const (
	FormatSky      Format = "sky.toml"
	FormatWrangler Format = "wrangler.jsonc"
)

// WorkerConfig is the normalized, format-independent Cloudflare Worker configuration.
type WorkerConfig struct {
	// Source metadata.
	Dir        string `json:"dir"`
	ConfigFile string `json:"config_file"`
	Format     Format `json:"format"`

	// Core Worker settings.
	Name               string   `json:"name"`
	AccountID          string   `json:"account_id,omitempty"`
	Main               string   `json:"main,omitempty"`
	CompatibilityDate  string   `json:"compatibility_date,omitempty"`
	CompatibilityFlags []string `json:"compatibility_flags,omitempty"`
	WorkersDev         *bool    `json:"workers_dev,omitzero"`
	PreviewURLs        *bool    `json:"preview_urls,omitzero"`
	KeepVars           *bool    `json:"keep_vars,omitzero"`
	NoBundle           *bool    `json:"no_bundle,omitzero"`
	BuildCommand       string   `json:"build_command,omitempty"` // Runs in Dir before bundling.
	Minify             *bool    `json:"minify,omitzero"`

	// Static assets configuration.
	Assets *AssetsConfig `json:"assets,omitzero"`

	// Routing & triggers.
	Domains []string      `json:"domains,omitempty"`
	Routes  []RouteConfig `json:"routes,omitempty"`
	Crons   []string      `json:"crons,omitempty"`

	// Bindings.
	Vars           map[string]string         `json:"vars,omitempty"`
	JSONVars       map[string]jsontext.Value `json:"json_vars,omitempty"`
	Secrets        []string                  `json:"secrets,omitempty"`
	D1Databases    []D1Binding               `json:"d1_databases,omitempty"`
	R2Buckets      []R2Binding               `json:"r2_buckets,omitempty"`
	KVNamespaces   []KVBinding               `json:"kv_namespaces,omitempty"`
	DurableObjects []DurableObjectBinding    `json:"durable_objects,omitempty"`
	SendEmail      []SendEmailBinding        `json:"send_email,omitempty"`
	RateLimits     []RateLimitBinding        `json:"ratelimits,omitempty"`
	Services       []ServiceBinding          `json:"services,omitempty"`
	Images         *ImagesBinding            `json:"images,omitzero"`

	// Durable Object lifecycle.
	Migrations []MigrationConfig       `json:"migrations,omitempty"`
	Exports    map[string]ExportConfig `json:"exports,omitempty"`

	// Observability, placement and limits.
	Observability *ObservabilityConfig `json:"observability,omitzero"`
	Placement     *PlacementConfig     `json:"placement,omitzero"`
	Limits        *LimitsConfig        `json:"limits,omitzero"`
}

// AssetsConfig describes Workers Static Assets settings.
type AssetsConfig struct {
	Directory        string          `json:"directory,omitempty"`
	Binding          string          `json:"binding,omitempty"`
	HTMLHandling     string          `json:"html_handling,omitempty"`
	NotFoundHandling string          `json:"not_found_handling,omitempty"`
	BasePath         string          `json:"base_path,omitempty"`
	RunWorkerFirst   *RunWorkerFirst `json:"run_worker_first,omitzero"`
}

// RunWorkerFirst represents Wrangler's `run_worker_first` setting, which may be
// either a boolean (true/false) or a list of route patterns (with optional `!` negations).
type RunWorkerFirst struct {
	All      *bool
	Patterns []string
}

// RunWorkerFirstBool creates a boolean RunWorkerFirst value.
func RunWorkerFirstBool(v bool) *RunWorkerFirst {
	return &RunWorkerFirst{All: &v}
}

// RunWorkerFirstPatterns creates a pattern-list RunWorkerFirst value.
func RunWorkerFirstPatterns(patterns []string) *RunWorkerFirst {
	return &RunWorkerFirst{Patterns: slices.Clone(patterns)}
}

// IsAllTrue reports whether run_worker_first is explicitly boolean true.
func (r *RunWorkerFirst) IsAllTrue() bool {
	return r != nil && r.All != nil && *r.All
}

// Matches reports whether pathname would invoke the Worker before static assets.
func (r *RunWorkerFirst) Matches(pathname string) bool {
	if r == nil {
		return false
	}
	if r.All != nil {
		return *r.All
	}
	matched := false
	for _, pattern := range r.Patterns {
		p, negative := strings.CutPrefix(pattern, "!")
		re := "^" + strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*") + "$"
		if ok, _ := regexp.MatchString(re, pathname); ok {
			if negative {
				return false
			}
			matched = true
		}
	}
	return matched
}

// MarshalJSONTo encodes a boolean or a list of patterns.
func (r *RunWorkerFirst) MarshalJSONTo(enc *jsontext.Encoder) error {
	if r.All != nil {
		return json.MarshalEncode(enc, *r.All)
	}
	return json.MarshalEncode(enc, r.Patterns)
}

// UnmarshalJSONFrom decodes a boolean or a list of patterns.
func (r *RunWorkerFirst) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	switch dec.PeekKind() {
	case '[':
		return json.UnmarshalDecode(dec, &r.Patterns)
	case 't', 'f':
		return json.UnmarshalDecode(dec, &r.All)
	}
	return errors.New("run_worker_first must be true, false or a list of patterns")
}

// RouteConfig represents a Cloudflare Zone Route attached to a Worker.
type RouteConfig struct {
	Pattern  string `json:"pattern"`
	ZoneName string `json:"zone_name,omitempty"`
	ZoneID   string `json:"zone_id,omitempty"`
}

// D1Binding binds a D1 SQLite database.
type D1Binding struct {
	Binding      string `json:"binding"`
	DatabaseName string `json:"database_name,omitempty"`
	DatabaseID   string `json:"database_id"`

	// MigrationsDir holds the .sql files a deploy applies before the Worker goes live.
	MigrationsDir   string `json:"migrations_dir,omitempty"`
	MigrationsTable string `json:"migrations_table,omitempty"`
}

// R2Binding binds an R2 object storage bucket.
type R2Binding struct {
	Binding      string `json:"binding"`
	BucketName   string `json:"bucket_name"`
	Jurisdiction string `json:"jurisdiction,omitempty"`
}

// KVBinding binds a Workers KV namespace.
type KVBinding struct {
	Binding string `json:"binding"`
	ID      string `json:"id"`
}

// DurableObjectBinding binds a Durable Object namespace.
type DurableObjectBinding struct {
	Name        string `json:"name"`
	ClassName   string `json:"class_name"`
	ScriptName  string `json:"script_name,omitempty"`
	Environment string `json:"environment,omitempty"`
}

// SendEmailBinding binds Cloudflare Email Sending.
type SendEmailBinding struct {
	Name                        string   `json:"name"`
	DestinationAddress          string   `json:"destination_address,omitempty"`
	AllowedDestinationAddresses []string `json:"allowed_destination_addresses,omitempty"`
	AllowedSenderAddresses      []string `json:"allowed_sender_addresses,omitempty"`
}

// RateLimitSimple defines simple fixed-window rate-limiting parameters.
type RateLimitSimple struct {
	Limit  int `json:"limit"`
	Period int `json:"period"`
}

// RateLimitBinding binds a Workers Rate Limiting namespace.
type RateLimitBinding struct {
	Name        string          `json:"name"`
	NamespaceID string          `json:"namespace_id"`
	Simple      RateLimitSimple `json:"simple"`
	Scope       string          `json:"scope,omitempty"`
}

// ServiceBinding binds another Cloudflare Worker via Service Bindings.
type ServiceBinding struct {
	Binding     string `json:"binding"`
	Service     string `json:"service"`
	Environment string `json:"environment,omitempty"`
	Entrypoint  string `json:"entrypoint,omitempty"`
}

// ImagesBinding binds Cloudflare Images transformation API.
type ImagesBinding struct {
	Binding string `json:"binding"`
}

// RenamedClass records a Durable Object class rename in a migration step.
type RenamedClass struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// TransferredClass records a Durable Object class transfer in a migration step.
type TransferredClass struct {
	From       string `json:"from"`
	FromScript string `json:"from_script"`
	To         string `json:"to"`
}

// MigrationConfig describes a Durable Objects migration tag and operations.
type MigrationConfig struct {
	Tag                string             `json:"tag"`
	NewClasses         []string           `json:"new_classes,omitempty"`
	NewSQLiteClasses   []string           `json:"new_sqlite_classes,omitempty"`
	RenamedClasses     []RenamedClass     `json:"renamed_classes,omitempty"`
	DeletedClasses     []string           `json:"deleted_classes,omitempty"`
	TransferredClasses []TransferredClass `json:"transferred_classes,omitempty"`
}

// ExportConfig declares a Durable Object class the Worker exports.
type ExportConfig struct {
	Type    string `json:"type"`
	Storage string `json:"storage,omitempty"`
	State   string `json:"state,omitempty"`
}

// ObservabilityLogs configures Workers Logs.
type ObservabilityLogs struct {
	Enabled          *bool    `json:"enabled,omitzero"`
	HeadSamplingRate *float64 `json:"head_sampling_rate,omitzero"`
	InvocationLogs   *bool    `json:"invocation_logs,omitzero"`
}

// ObservabilityTraces configures Workers Traces.
type ObservabilityTraces struct {
	Enabled          *bool    `json:"enabled,omitzero"`
	HeadSamplingRate *float64 `json:"head_sampling_rate,omitzero"`
}

// ObservabilityConfig configures Workers Observability.
type ObservabilityConfig struct {
	Enabled          *bool                `json:"enabled,omitzero"`
	HeadSamplingRate *float64             `json:"head_sampling_rate,omitzero"`
	Logs             *ObservabilityLogs   `json:"logs,omitzero"`
	Traces           *ObservabilityTraces `json:"traces,omitzero"`
}

// PlacementConfig configures Smart Placement.
type PlacementConfig struct {
	Mode string `json:"mode,omitempty"`
	Hint string `json:"hint,omitempty"`
}

// LimitsConfig configures runtime CPU limits.
type LimitsConfig struct {
	CPUMs int `json:"cpu_ms,omitzero"`
}

// AllRoutePatterns returns all custom domains and zone route patterns combined,
// useful for site linters (like `lyn`) verifying that a site's host is routed.
func (c *WorkerConfig) AllRoutePatterns() []string {
	out := make([]string, 0, len(c.Domains)+len(c.Routes))
	out = append(out, c.Domains...)
	for _, r := range c.Routes {
		if r.Pattern != "" {
			out = append(out, r.Pattern)
		}
	}
	return out
}

// HasWorkerScript reports whether this config has a JS/TS Worker entrypoint.
func (c *WorkerConfig) HasWorkerScript() bool {
	return strings.TrimSpace(c.Main) != ""
}

// HasAssets reports whether this config specifies a static assets directory.
func (c *WorkerConfig) HasAssets() bool {
	return c.Assets != nil && strings.TrimSpace(c.Assets.Directory) != ""
}

// AssetsDirAbs returns the absolute path to the static assets directory, or "".
func (c *WorkerConfig) AssetsDirAbs() string {
	if !c.HasAssets() {
		return ""
	}
	if filepath.IsAbs(c.Assets.Directory) {
		return filepath.Clean(c.Assets.Directory)
	}
	return filepath.Join(c.Dir, c.Assets.Directory)
}

// MainAbs returns the absolute path to the Worker entrypoint script, or "".
func (c *WorkerConfig) MainAbs() string {
	if !c.HasWorkerScript() {
		return ""
	}
	if filepath.IsAbs(c.Main) {
		return filepath.Clean(c.Main)
	}
	return filepath.Join(c.Dir, c.Main)
}

// Load reads the Worker configuration from a directory or a config file. A
// setting sky does not deploy is an error, so it is never dropped silently.
func Load(path string) (*WorkerConfig, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		dir := path
		path = filepath.Join(dir, string(FormatSky))
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			path = filepath.Join(dir, string(FormatWrangler))
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("no %s or %s in %s", FormatSky, FormatWrangler, dir)
			}
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	format, parseFile := FormatWrangler, parseJSONC
	if filepath.Ext(path) == ".toml" {
		format, parseFile = FormatSky, parseTOML
	}
	cfg, err := parseFile(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}

	cfg.Dir = filepath.Dir(path)
	cfg.ConfigFile = path
	cfg.Format = format
	normalizeConfig(cfg)
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func normalizeConfig(cfg *WorkerConfig) {
	if len(cfg.Secrets) > 0 {
		slices.Sort(cfg.Secrets)
		cfg.Secrets = slices.Compact(cfg.Secrets)
	}
	if len(cfg.Vars) == 0 {
		cfg.Vars = nil
	}
	if len(cfg.JSONVars) == 0 {
		cfg.JSONVars = nil
	}
	if len(cfg.Exports) == 0 {
		cfg.Exports = nil
	}
	var domains []string
	for _, d := range cfg.Domains {
		if d != "" && !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	cfg.Domains = domains
}

func validateConfig(cfg *WorkerConfig) error {
	if strings.TrimSpace(cfg.Name) == "" {
		return errors.New("worker config is missing required field \"name\"")
	}
	if !cfg.HasWorkerScript() && !cfg.HasAssets() {
		return fmt.Errorf("worker %q has neither a script (main) nor an assets directory", cfg.Name)
	}
	if cfg.HasWorkerScript() && cfg.CompatibilityDate == "" {
		return fmt.Errorf("worker %q is missing compatibility_date", cfg.Name)
	}
	if !cfg.HasWorkerScript() && cfg.Assets.RunWorkerFirst != nil {
		return fmt.Errorf("worker %q sets assets.run_worker_first without a script (main)", cfg.Name)
	}
	for name, export := range cfg.Exports {
		if export.Type != "durable-object" {
			return fmt.Errorf("exports.%s has unsupported type %q (expected \"durable-object\")", name, export.Type)
		}
	}
	return nil
}
