package config

import (
	"bytes"
	"encoding/json"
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
	FormatSkyTOML      Format = "sky.toml"
	FormatWranglerJSON Format = "wrangler.jsonc"
	FormatWranglerTOML Format = "wrangler.toml"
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
	WorkersDev         *bool    `json:"workers_dev,omitempty"`
	PreviewURLs        *bool    `json:"preview_urls,omitempty"`
	KeepVars           *bool    `json:"keep_vars,omitempty"`
	NoBundle           *bool    `json:"no_bundle,omitempty"`
	BuildCommand       string   `json:"build_command,omitempty"` // Runs in Dir before bundling.
	Minify             *bool    `json:"minify,omitempty"`

	// Static assets configuration.
	Assets *AssetsConfig `json:"assets,omitempty"`

	// Routing & triggers.
	Domains []string      `json:"domains,omitempty"`
	Routes  []RouteConfig `json:"routes,omitempty"`
	Crons   []string      `json:"crons,omitempty"`

	// Bindings.
	Vars           map[string]string      `json:"vars,omitempty"`
	JSONVars       map[string]any         `json:"json_vars,omitempty"`
	Secrets        []string               `json:"secrets,omitempty"`
	D1Databases    []D1Binding            `json:"d1_databases,omitempty"`
	R2Buckets      []R2Binding            `json:"r2_buckets,omitempty"`
	KVNamespaces   []KVBinding            `json:"kv_namespaces,omitempty"`
	DurableObjects []DurableObjectBinding `json:"durable_objects,omitempty"`
	SendEmail      []SendEmailBinding     `json:"send_email,omitempty"`
	RateLimits     []RateLimitBinding     `json:"ratelimits,omitempty"`
	Services       []ServiceBinding       `json:"services,omitempty"`
	Images         *ImagesBinding         `json:"images,omitempty"`

	// Durable Object lifecycle.
	Migrations []MigrationConfig       `json:"migrations,omitempty"`
	Exports    map[string]ExportConfig `json:"exports,omitempty"`

	// Observability, placement and limits.
	Observability *ObservabilityConfig `json:"observability,omitempty"`
	Placement     *PlacementConfig     `json:"placement,omitempty"`
	Limits        *LimitsConfig        `json:"limits,omitempty"`
}

// AssetsConfig describes Workers Static Assets settings.
type AssetsConfig struct {
	Directory        string          `json:"directory,omitempty"`
	Binding          string          `json:"binding,omitempty"`
	HTMLHandling     string          `json:"html_handling,omitempty"`
	NotFoundHandling string          `json:"not_found_handling,omitempty"`
	BasePath         string          `json:"base_path,omitempty"`
	RunWorkerFirst   *RunWorkerFirst `json:"run_worker_first,omitempty"`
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

// MarshalJSON encodes RunWorkerFirst as a JSON boolean or array of strings.
func (r *RunWorkerFirst) MarshalJSON() ([]byte, error) {
	if r == nil {
		return []byte("null"), nil
	}
	if r.All != nil {
		return json.Marshal(*r.All)
	}
	if r.Patterns != nil {
		return json.Marshal(r.Patterns)
	}
	return []byte("null"), nil
}

// UnmarshalJSON decodes a JSON boolean or array of strings into RunWorkerFirst.
func (r *RunWorkerFirst) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		r.All = nil
		r.Patterns = nil
		return nil
	}
	if trimmed[0] == '[' {
		var patterns []string
		if err := json.Unmarshal(trimmed, &patterns); err != nil {
			return fmt.Errorf("run_worker_first must be a boolean or list of strings: %w", err)
		}
		r.All = nil
		r.Patterns = patterns
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err != nil {
		return fmt.Errorf("run_worker_first must be a boolean or list of strings: %w", err)
	}
	r.All = &b
	r.Patterns = nil
	return nil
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
	Enabled          *bool    `json:"enabled,omitempty"`
	HeadSamplingRate *float64 `json:"head_sampling_rate,omitempty"`
	InvocationLogs   *bool    `json:"invocation_logs,omitempty"`
}

// ObservabilityTraces configures Workers Traces.
type ObservabilityTraces struct {
	Enabled          *bool    `json:"enabled,omitempty"`
	HeadSamplingRate *float64 `json:"head_sampling_rate,omitempty"`
}

// ObservabilityConfig configures Workers Observability.
type ObservabilityConfig struct {
	Enabled          *bool                `json:"enabled,omitempty"`
	HeadSamplingRate *float64             `json:"head_sampling_rate,omitempty"`
	Logs             *ObservabilityLogs   `json:"logs,omitempty"`
	Traces           *ObservabilityTraces `json:"traces,omitempty"`
}

// PlacementConfig configures Smart Placement.
type PlacementConfig struct {
	Mode string `json:"mode,omitempty"`
	Hint string `json:"hint,omitempty"`
}

// LimitsConfig configures runtime CPU limits.
type LimitsConfig struct {
	CPUMs int `json:"cpu_ms,omitempty"`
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

var detectOrder = []struct {
	filename string
	format   Format
}{
	{"sky.toml", FormatSkyTOML},
	{"wrangler.jsonc", FormatWranglerJSON},
	{"wrangler.json", FormatWranglerJSON},
	{"wrangler.toml", FormatWranglerTOML},
}

// Detect finds the primary Worker configuration file in dir.
func Detect(dir string) (configPath string, format Format, err error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for _, cand := range detectOrder {
		p := filepath.Join(absDir, cand.filename)
		if info, statErr := os.Stat(p); statErr == nil && !info.IsDir() {
			return p, cand.format, nil
		}
	}
	return "", "", fmt.Errorf("no Worker configuration found in %s (expected sky.toml, wrangler.jsonc, wrangler.json, or wrangler.toml)", absDir)
}

// Load reads the Worker configuration from a directory or config file path. A
// setting sky does not deploy is an error, so it is never dropped silently.
func Load(path string) (*WorkerConfig, error) {
	if path == "" {
		path = "."
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, err
	}

	var configPath string
	var format Format
	if info.IsDir() {
		configPath, format, err = Detect(absPath)
		if err != nil {
			return nil, err
		}
	} else {
		configPath = absPath
		switch strings.ToLower(filepath.Ext(absPath)) {
		case ".toml":
			format = FormatSkyTOML
			if filepath.Base(absPath) == "wrangler.toml" {
				format = FormatWranglerTOML
			}
		case ".json", ".jsonc":
			format = FormatWranglerJSON
		default:
			return nil, fmt.Errorf("unsupported config file %s", absPath)
		}
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var cfg *WorkerConfig
	if format == FormatWranglerJSON {
		cfg, err = ParseJSONC(data)
	} else {
		cfg, err = ParseTOML(data)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(configPath), err)
	}

	cfg.Dir = filepath.Dir(configPath)
	cfg.ConfigFile = configPath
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
	// Deduplicate domains while preserving order.
	if len(cfg.Domains) > 1 {
		seen := make(map[string]struct{}, len(cfg.Domains))
		dedup := cfg.Domains[:0]
		for _, d := range cfg.Domains {
			if d == "" {
				continue
			}
			if _, ok := seen[d]; !ok {
				seen[d] = struct{}{}
				dedup = append(dedup, d)
			}
		}
		cfg.Domains = dedup
	}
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
