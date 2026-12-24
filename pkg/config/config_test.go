package config_test

import (
	"encoding/json"
	"fmt"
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

func TestTOMLAndJSONCShareOneSchema(t *testing.T) {
	fromTOML, err := config.ParseTOML([]byte(`
name = "demo"
main = "worker.js"
compatibility_date = "2026-12-16"
workers_dev = false
domains = ["demo.example.com"]
routes = [{ pattern = "example.com/api/*", zone_name = "example.com" }]
triggers.crons = ["0 3 * * *"]
secrets.required = ["API_KEY"]
exports.State = { type = "durable-object", storage = "sqlite" }

[assets]
directory = "./public"
binding = "ASSETS"
run_worker_first = ["/api/*"]

[vars]
ENV = "prod"
BIG = 9007199254740993

[[durable_objects.bindings]]
name = "STATE"
class_name = "State"

[[d1_databases]]
binding = "DB"
database_id = "uuid-1"
`))
	if err != nil {
		t.Fatal(err)
	}
	fromJSONC, err := config.ParseJSONC([]byte(`{
		"$schema": "./node_modules/wrangler/config-schema.json", // editor only
		"name": "demo", "main": "worker.js", "compatibility_date": "2026-12-16", "workers_dev": false,
		"routes": [
			{ "pattern": "demo.example.com", "custom_domain": true },
			{ "pattern": "example.com/api/*", "zone_name": "example.com" },
		],
		"triggers": { "crons": ["0 3 * * *"] },
		"secrets": { "required": ["API_KEY"] },
		"exports": { "State": { "type": "durable-object", "storage": "sqlite" } },
		"assets": { "directory": "./public", "binding": "ASSETS", "run_worker_first": ["/api/*"] },
		"vars": { "ENV": "prod", "BIG": 9007199254740993 },
		"durable_objects": { "bindings": [{ "name": "STATE", "class_name": "State" }] },
		"d1_databases": [{ "binding": "DB", "database_id": "uuid-1" }],
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromTOML, fromJSONC) {
		a, _ := json.Marshal(fromTOML)
		b, _ := json.Marshal(fromJSONC)
		t.Fatalf("configs differ\n%s\n%s", a, b)
	}
	if fromTOML.Vars["ENV"] != "prod" || fmt.Sprint(fromTOML.JSONVars["BIG"]) != "9007199254740993" || !fromTOML.Assets.RunWorkerFirst.Matches("/api/v1") {
		t.Fatalf("unexpected config: %+v", fromTOML)
	}
}

func TestUnsupportedSettingsFail(t *testing.T) {
	for _, src := range []string{
		`queues = { producers = [{ queue = "q", binding = "Q" }] }`,
		`env.staging = { name = "demo-staging" }`,
		`build = { command = "npm run build", cwd = "web" }`,
		`assets = { directory = "./public", run_worker_frist = true }`,
		`routes = [{ pattern = "example.com/*", zone = "example.com" }]`,
	} {
		if _, err := config.ParseTOML([]byte("name = \"demo\"\n" + src)); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%s: expected an unknown field error, got %v", src, err)
		}
	}
}

func TestEmptyCronListIsKept(t *testing.T) {
	cfg, err := config.ParseTOML([]byte("name = \"demo\"\ntriggers.crons = []"))
	if err != nil || cfg.Crons == nil || len(cfg.Crons) != 0 {
		t.Fatalf("expected an explicit empty list, got %#v (%v)", cfg, err)
	}
}
