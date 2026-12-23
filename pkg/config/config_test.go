package config_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/beint-no/sky/pkg/config"
)

func TestStripJSONC(t *testing.T) {
	input := `{
		// Top comment
		"url": "https://app.reai.no/path/*not-comment*/",
		/* Block comment
		   across lines */
		"escaped": "quote\"//still-string",
		"list": [
			"a",
			"b", // trailing comma
		],
	}`
	clean := config.StripJSONC([]byte(input))
	var got map[string]any
	if err := json.Unmarshal(clean, &got); err != nil {
		t.Fatalf("unmarshal stripped JSONC failed: %v\noutput:\n%s", err, clean)
	}
	if got["url"] != "https://app.reai.no/path/*not-comment*/" {
		t.Fatalf("URL corrupted: %q", got["url"])
	}
	if got["escaped"] != `quote"//still-string` {
		t.Fatalf("escaped string corrupted: %q", got["escaped"])
	}
}

func TestParseCloudflareTSModeConditional(t *testing.T) {
	cfSrc := `
import { bindings, defineConfig, exports } from "cf/config";

export default defineConfig(({ mode }) => ({
	worker: {
		name: "apps-reai-no",
		compatibilityDate: "2026-12-16",
		entrypoint: "worker.js",
		workersDev: false,
		previewUrls: false,
		observability: { enabled: true },
		assets: {
			notFoundHandling: "404-page",
			runWorkerFirst: ["/app/*"],
		},
		...(mode === "ci" ? {} : { domains: ["apps.reai.no"] }),
		env: {
			SESSION_SECRET: bindings.secret(),
			REAI_ORIGIN: bindings.text("https://app.reai.no"),
			SVENN_TIMESHEET_WRITE: bindings.durableObject({
				worker: "apps-reai-no",
				exportName: "SvennTimesheetWrite",
			}),
			ASSETS: bindings.assets(),
		},
		exports: {
			SvennTimesheetWrite: exports.durableObject({ storage: "sqlite" }),
		},
	},
}));
`
	wrSrc := `
import { defineWranglerConfig } from "wrangler/experimental-config";
export default defineWranglerConfig({ assetsDirectory: "./public" });
`

	// Default mode: domains included.
	cfg, err := config.ParseCloudflareTS([]byte(cfSrc), []byte(wrSrc), config.LoadOptions{})
	if err != nil {
		t.Fatalf("ParseCloudflareTS default mode failed: %v", err)
	}
	if cfg.Name != "apps-reai-no" || cfg.Main != "worker.js" {
		t.Fatalf("unexpected name/main: %q / %q", cfg.Name, cfg.Main)
	}
	if !reflect.DeepEqual(cfg.Domains, []string{"apps.reai.no"}) {
		t.Fatalf("expected domains [apps.reai.no], got %v", cfg.Domains)
	}
	if cfg.Assets == nil || cfg.Assets.Directory != "./public" || cfg.Assets.Binding != "ASSETS" {
		t.Fatalf("unexpected assets config: %+v", cfg.Assets)
	}
	if !cfg.Assets.RunWorkerFirst.Matches("/app/settings") || cfg.Assets.RunWorkerFirst.Matches("/index.html") {
		t.Fatalf("RunWorkerFirst matching failed")
	}
	if cfg.Vars["REAI_ORIGIN"] != "https://app.reai.no" {
		t.Fatalf("unexpected vars: %+v", cfg.Vars)
	}
	if !reflect.DeepEqual(cfg.Secrets, []string{"SESSION_SECRET"}) {
		t.Fatalf("unexpected secrets: %v", cfg.Secrets)
	}
	if len(cfg.DurableObjects) != 1 || cfg.DurableObjects[0].ClassName != "SvennTimesheetWrite" {
		t.Fatalf("unexpected durable objects: %+v", cfg.DurableObjects)
	}
	if exp, ok := cfg.Exports["SvennTimesheetWrite"]; !ok || exp.Type != "durable-object" || exp.Storage != "sqlite" {
		t.Fatalf("unexpected exports: %+v", cfg.Exports)
	}

	// CI mode: domains omitted.
	ciCfg, err := config.ParseCloudflareTS([]byte(cfSrc), []byte(wrSrc), config.LoadOptions{Mode: "ci"})
	if err != nil {
		t.Fatalf("ParseCloudflareTS ci mode failed: %v", err)
	}
	if len(ciCfg.Domains) != 0 {
		t.Fatalf("expected no domains in ci mode, got %v", ciCfg.Domains)
	}
}

func TestParseCloudflareTSAllBindingsAndTriggers(t *testing.T) {
	cfSrc := `
import { bindings, defineConfig, triggers } from "cf/config";

export default defineConfig({
	worker: {
		name: "kitchen-sink",
		compatibilityDate: "2026-12-16",
		compatibilityFlags: ["nodejs_compat"],
		entrypoint: "worker/index.js",
		workersDev: false,
		previewUrls: false,
		assets: {
			notFoundHandling: "404-page",
			runWorkerFirst: ["/*", "!/_assets/*", "!/video/*"],
		},
		triggers: [
			triggers.fetch({ pattern: "eteo.no/*", zone: "eteo.no" }),
			triggers.cron("*/10 * * * *"),
		],
		env: {
			DB: bindings.d1({ name: "my-db", id: "db-123" }),
			FILES: bindings.r2({ bucketName: "my-bucket" }),
			KV: bindings.kv({ id: "kv-456" }),
			IMAGES: bindings.images(),
			AUTH: bindings.service({ worker: "auth-svc" }),
			EMAIL: bindings.sendEmail({ allowedSenderAddresses: ["a@example.com"], dev: { remote: true } }),
			LIMIT: bindings.rateLimit({ namespace: "2202601", simple: { limit: 30, period: 60 } }),
			ASSETS: bindings.assets(),
		},
	},
});
`
	cfg, err := config.ParseCloudflareTS([]byte(cfSrc), nil, config.LoadOptions{})
	if err != nil {
		t.Fatalf("ParseCloudflareTS failed: %v", err)
	}
	if len(cfg.Routes) != 1 || cfg.Routes[0].Pattern != "eteo.no/*" || cfg.Routes[0].ZoneName != "eteo.no" {
		t.Fatalf("unexpected routes: %+v", cfg.Routes)
	}
	if !reflect.DeepEqual(cfg.Crons, []string{"*/10 * * * *"}) {
		t.Fatalf("unexpected crons: %v", cfg.Crons)
	}
	if len(cfg.D1Databases) != 1 || cfg.D1Databases[0].DatabaseID != "db-123" {
		t.Fatalf("unexpected d1: %+v", cfg.D1Databases)
	}
	if len(cfg.R2Buckets) != 1 || cfg.R2Buckets[0].BucketName != "my-bucket" {
		t.Fatalf("unexpected r2: %+v", cfg.R2Buckets)
	}
	if len(cfg.KVNamespaces) != 1 || cfg.KVNamespaces[0].ID != "kv-456" {
		t.Fatalf("unexpected kv: %+v", cfg.KVNamespaces)
	}
	if cfg.Images == nil || cfg.Images.Binding != "IMAGES" {
		t.Fatalf("unexpected images: %+v", cfg.Images)
	}
	if len(cfg.Services) != 1 || cfg.Services[0].Service != "auth-svc" {
		t.Fatalf("unexpected services: %+v", cfg.Services)
	}
	if len(cfg.SendEmail) != 1 || len(cfg.SendEmail[0].AllowedSenderAddresses) != 1 {
		t.Fatalf("unexpected sendEmail: %+v", cfg.SendEmail)
	}
	if len(cfg.RateLimits) != 1 || cfg.RateLimits[0].NamespaceID != "2202601" || cfg.RateLimits[0].Simple.Limit != 30 {
		t.Fatalf("unexpected rateLimits: %+v", cfg.RateLimits)
	}
	if !cfg.Assets.RunWorkerFirst.Matches("/hello") || cfg.Assets.RunWorkerFirst.Matches("/_assets/app.js") {
		t.Fatalf("negated RunWorkerFirst patterns failed")
	}
}

func TestParseSkyTOML(t *testing.T) {
	src := `
name = "demo-worker"
main = "src/index.ts"
compatibility_date = "2026-12-16"
compatibility_flags = ["nodejs_compat"]
workers_dev = false
preview_urls = false
keep_vars = true
domains = ["demo.example.com"]
crons = ["0 3 * * *"]
secrets = ["API_KEY"]

[assets]
directory = "./public"
binding = "ASSETS"
not_found_handling = "404-page"
html_handling = "auto-trailing-slash"
run_worker_first = ["/api/*"]

[vars]
ENV = "prod"

[[d1]]
binding = "DB"
name = "demo-db"
id = "uuid-1"

[[r2]]
binding = "FILES"
bucket = "demo-files"

[[kv]]
binding = "CACHE"
id = "kv-1"

[[durable_objects]]
binding = "STATE"
class_name = "DemoState"

[exports.DemoState]
type = "durable-object"
storage = "sqlite"

[observability]
enabled = true

[observability.logs]
enabled = true
head_sampling_rate = 1.0
`
	cfg, err := config.ParseTOML([]byte(src), config.FormatSkyTOML, config.LoadOptions{})
	if err != nil {
		t.Fatalf("ParseTOML failed: %v", err)
	}
	if cfg.Name != "demo-worker" || cfg.Main != "src/index.ts" {
		t.Fatalf("unexpected name/main: %q / %q", cfg.Name, cfg.Main)
	}
	if cfg.Assets == nil || cfg.Assets.Directory != "./public" || !cfg.Assets.RunWorkerFirst.Matches("/api/v1") {
		t.Fatalf("unexpected assets: %+v", cfg.Assets)
	}
	if cfg.Vars["ENV"] != "prod" {
		t.Fatalf("unexpected vars: %+v", cfg.Vars)
	}
	if len(cfg.D1Databases) != 1 || len(cfg.R2Buckets) != 1 || len(cfg.KVNamespaces) != 1 || len(cfg.DurableObjects) != 1 {
		t.Fatalf("missing bindings in parsed sky.toml: %+v", cfg)
	}
}

func TestParseWranglerJSONCEnvOverride(t *testing.T) {
	src := `{
		"name": "stickstay-as",
		"main": "src/worker.js",
		"compatibility_date": "2026-12-16",
		"workers_dev": true,
		"preview_urls": false,
		// Comment with URL https://example.com
		"env": {
			"trade-local": {
				"durable_objects": { "bindings": [{ "name": "TRADE", "class_name": "TradeOrders" }] },
				"migrations": [{ "tag": "stickstay-trade-v1", "new_sqlite_classes": ["TradeOrders"] }],
			},
		},
		"assets": {
			"directory": "./public",
			"binding": "ASSETS",
			"run_worker_first": true,
		},
	}`
	cfg, err := config.ParseWranglerJSONC([]byte(src), config.LoadOptions{Env: "trade-local"})
	if err != nil {
		t.Fatalf("ParseWranglerJSONC with env failed: %v", err)
	}
	if cfg.Name != "stickstay-as-trade-local" {
		t.Fatalf("expected env-suffixed name, got %q", cfg.Name)
	}
	if len(cfg.DurableObjects) != 1 || len(cfg.Migrations) != 1 {
		t.Fatalf("expected env DO and migration, got %+v / %+v", cfg.DurableObjects, cfg.Migrations)
	}
	if !cfg.Assets.RunWorkerFirst.IsAllTrue() {
		t.Fatalf("expected run_worker_first=true")
	}
}

// TestWorkspaceCorpus verifies that sky/pkg/config parses 100% of real Cloudflare
// configs in the Respiro workspace when run locally (skipped cleanly in CI).
func TestWorkspaceCorpus(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping workspace corpus test in -short mode")
	}
	workspaceRoot := "/Users/gregtaube/r"
	roots := []string{
		filepath.Join(workspaceRoot, "gtm"),
		filepath.Join(workspaceRoot, "reai-apps", "web"),
		filepath.Join(workspaceRoot, "reai", "cloudflare-worker"),
		filepath.Join(workspaceRoot, "ecomtools", "worker"),
		filepath.Join(workspaceRoot, "reai", "customer-sites"),
	}
	if _, err := os.Stat(roots[0]); err != nil {
		t.Skip("workspace corpus not present in this environment")
	}

	var dirs []string
	seen := map[string]bool{}
	for _, r := range roots {
		_ = filepath.WalkDir(r, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" || name == "public" || name == ".lyn" || name == ".cloudflare" || name == ".wrangler" {
					return filepath.SkipDir
				}
				return nil
			}
			switch d.Name() {
			case "cloudflare.config.ts", "wrangler.jsonc", "wrangler.json", "wrangler.toml", "sky.toml":
				dir := filepath.Dir(path)
				if !seen[dir] {
					seen[dir] = true
					dirs = append(dirs, dir)
				}
			}
			return nil
		})
	}

	if len(dirs) < 100 {
		t.Fatalf("expected at least 100 worker configs in workspace, found %d", len(dirs))
	}

	var parsed int
	for _, dir := range dirs {
		rel, _ := filepath.Rel(workspaceRoot, dir)
		cfg, err := config.Load(dir, config.LoadOptions{})
		if err != nil {
			t.Errorf("Load(%s) failed: %v", rel, err)
			continue
		}
		if cfg.Name == "" {
			t.Errorf("Load(%s): empty worker name", rel)
			continue
		}
		// Also verify CI mode evaluates cleanly on cloudflare.config.ts.
		if cfg.Format == config.FormatCloudflareTS {
			if _, err := config.Load(dir, config.LoadOptions{Mode: "ci"}); err != nil {
				t.Errorf("Load(%s, mode=ci) failed: %v", rel, err)
				continue
			}
		}
		// Ensure valid JSON round-trip.
		if _, err := json.Marshal(cfg); err != nil {
			t.Errorf("Marshal(%s) failed: %v", rel, err)
			continue
		}
		parsed++
		_ = strings.TrimSpace(rel)
	}
	t.Logf("Successfully parsed %d/%d real workspace Worker configs with zero Node!", parsed, len(dirs))
}
