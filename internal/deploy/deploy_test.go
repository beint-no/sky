package deploy_test

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/beint-no/sky/internal/cfapi"
	"github.com/beint-no/sky/internal/deploy"
)

func TestDeployEndToEndMock(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "public"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "public", "index.html"), []byte("<h1>Sky</h1>"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "worker.js"), []byte(`export default { fetch() { return new Response("ok"); } };`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sky.toml"), []byte(`
name = "sky-demo"
main = "worker.js"
compatibility_date = "2026-12-16"
workers_dev = true
preview_urls = false
triggers.crons = ["*/15 * * * *"]

[assets]
directory = "./public"
binding = "ASSETS"
not_found_handling = "404-page"
run_worker_first = ["/api/*"]

[vars]
GREETING = "hello"
`), 0o644)

	// Dry-run works offline with zero credentials.
	dry, err := deploy.Run(context.Background(), deploy.Options{
		Dir:    dir,
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if !dry.DryRun || dry.WorkerName != "sky-demo" || dry.AssetsTotal != 1 || dry.BundleBytes == 0 {
		t.Fatalf("unexpected dry-run result: %+v", dry)
	}

	// Full deploy against mock Cloudflare API.
	ok := func(w http.ResponseWriter, result any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, map[string]any{"success": true, "result": result})
	}
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/a1/workers/scripts/sky-demo/assets-upload-session":
			ok(w, map[string]any{"jwt": "done-jwt", "buckets": [][]string{}})
		case r.Method == http.MethodPut && r.URL.Path == "/accounts/a1/workers/scripts/sky-demo":
			ok(w, map[string]string{"id": "sky-demo", "etag": "e1"})
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/a1/workers/scripts/sky-demo/subdomain":
			ok(w, map[string]bool{"enabled": true, "previews_enabled": false})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/a1/workers/subdomain":
			ok(w, map[string]string{"subdomain": "myacct"})
		case r.Method == http.MethodPut && r.URL.Path == "/accounts/a1/workers/scripts/sky-demo/schedules":
			ok(w, map[string]any{})
		default:
			t.Errorf("unexpected call: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := deploy.Run(context.Background(), deploy.Options{
		Dir:    dir,
		Client: &cfapi.Client{BaseURL: srv.URL, APIToken: "tok", AccountID: "a1"},
	})
	if err != nil {
		t.Fatalf("full deploy failed: %v", err)
	}
	if res.WorkerETag != "e1" || len(res.URLs) != 1 || res.URLs[0] != "https://sky-demo.myacct.workers.dev" {
		t.Fatalf("unexpected deploy result: %+v", res)
	}
	if len(calls) != 5 {
		t.Fatalf("expected 5 API calls, got %d: %v", len(calls), calls)
	}
}

func TestPreviewOnlyUploadsAVersion(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sky.toml"), []byte(`name = "sky-demo"
main = "worker.js"
compatibility_date = "2026-12-16"
domains = ["example.com"]
triggers.crons = ["0 * * * *"]
build.command = "echo 'export default { fetch: () => new Response(\"built\") }' > worker.js"
d1_databases = [{ binding = "DB", database_name = "db", database_id = "d1", migrations_dir = "migrations" }]
`), 0o600)
	os.Mkdir(filepath.Join(dir, "migrations"), 0o700)
	os.WriteFile(filepath.Join(dir, "migrations", "0001.sql"), []byte("CREATE TABLE t (id)"), 0o600)

	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /accounts/a1/workers/scripts/sky-demo/versions":
			if !strings.Contains(string(body), `"workers/alias":"pr-7"`) || !strings.Contains(string(body), "built") {
				t.Errorf("unexpected version upload: %s", body)
			}
			io.WriteString(w, `{"success":true,"result":{"id":"v1"}}`)
		case "GET /accounts/a1/workers/subdomain":
			io.WriteString(w, `{"success":true,"result":{"subdomain":"myacct"}}`)
		default:
			t.Errorf("a preview must not call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	opts := deploy.Options{Dir: dir, Preview: "pr-7", Client: &cfapi.Client{BaseURL: srv.URL, APIToken: "tok", AccountID: "a1"}}
	res, err := deploy.Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || len(res.URLs) != 1 || res.URLs[0] != "https://pr-7-sky-demo.myacct.workers.dev" {
		t.Fatalf("unexpected preview: %v %v", calls, res.URLs)
	}
	opts.Preview = "PR_7"
	if _, err := deploy.Run(context.Background(), opts); err == nil {
		t.Fatal("expected an invalid alias to fail")
	}
}
