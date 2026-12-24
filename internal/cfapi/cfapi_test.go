package cfapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/beint-no/sky/internal/assets"
	"github.com/beint-no/sky/internal/bundler"
	"github.com/beint-no/sky/internal/cfapi"
	"github.com/beint-no/sky/pkg/config"
)

func cfOK(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, map[string]any{
		"success": true,
		"errors":  []any{},
		"result":  result,
	})
}

func TestAccountAutoDiscoveryAndRetries(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/accounts" {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":503,"message":"busy"}]}`))
				return
			}
			cfOK(w, []map[string]string{{"id": "acct-123", "name": "Respiro"}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := &cfapi.Client{
		BaseURL:  srv.URL,
		APIToken: "test-tok",
	}
	id, err := client.ResolveAccountID(context.Background())
	if err != nil {
		t.Fatalf("ResolveAccountID failed: %v", err)
	}
	if id != "acct-123" || attempts.Load() != 2 {
		t.Fatalf("expected acct-123 after 2 attempts, got %q (%d attempts)", id, attempts.Load())
	}
}

func TestUploadAssetsBulkAndDedup(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>Hello</h1>"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "app.txt"), []byte("plain"), 0o644)
	bundle, err := assets.Scan(dir)
	if err != nil {
		t.Fatal(err)
	}

	var uploadedParts map[string]string
	var uploadContentTypes map[string]string
	sessionCalls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct-1/workers/scripts/demo/assets-upload-session":
			sessionCalls++
			var req struct {
				Manifest map[string]assets.ManifestEntry `json:"manifest"`
			}
			if err := json.UnmarshalRead(r.Body, &req); err != nil {
				t.Errorf("decode manifest: %v", err)
			}
			if len(req.Manifest) != 2 {
				t.Errorf("expected 2 manifest entries, got %d", len(req.Manifest))
			}
			if sessionCalls == 1 {
				cfOK(w, map[string]any{
					"jwt":     "upload-session-jwt",
					"buckets": [][]string{{bundle.Manifest["/index.html"].Hash, bundle.Manifest["/app.txt"].Hash}},
				})
			} else {
				// Second deploy: 0 missing buckets -> immediate completion JWT.
				cfOK(w, map[string]any{
					"jwt":     "dedup-completion-jwt",
					"buckets": [][]string{},
				})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct-1/workers/assets/upload":
			if r.URL.Query().Get("base64") != "true" {
				t.Errorf("expected ?base64=true")
			}
			if r.Header.Get("Authorization") != "Bearer upload-session-jwt" {
				t.Errorf("expected upload session bearer token, got %q", r.Header.Get("Authorization"))
			}
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				t.Errorf("parse media type: %v", err)
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			uploadedParts = make(map[string]string)
			uploadContentTypes = make(map[string]string)
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("next part: %v", err)
					break
				}
				b, _ := io.ReadAll(p)
				decoded, err := base64.StdEncoding.DecodeString(string(b))
				if err != nil {
					t.Errorf("part %s not valid base64: %v", p.FormName(), err)
				}
				uploadedParts[p.FormName()] = string(decoded)
				uploadContentTypes[p.FormName()] = p.Header.Get("Content-Type")
			}
			cfOK(w, map[string]string{"jwt": "final-completion-jwt"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := &cfapi.Client{BaseURL: srv.URL, APIToken: "tok", AccountID: "acct-1"}

	// First upload: 2 files uploaded.
	res1, err := client.UploadAssets(context.Background(), "demo", bundle)
	if err != nil {
		t.Fatalf("first UploadAssets failed: %v", err)
	}
	if res1.JWT != "final-completion-jwt" || res1.UploadedFiles != 2 || res1.ReusedFiles != 0 {
		t.Fatalf("unexpected first upload result: %+v", res1)
	}
	htmlHash := bundle.Manifest["/index.html"].Hash
	if uploadedParts[htmlHash] != "<h1>Hello</h1>" {
		t.Fatalf("unexpected uploaded html content: %q", uploadedParts[htmlHash])
	}
	if uploadContentTypes[htmlHash] != "text/html; charset=utf-8" {
		t.Fatalf("unexpected uploaded html content-type: %q", uploadContentTypes[htmlHash])
	}

	// Second upload: 0 files uploaded (dedup!).
	res2, err := client.UploadAssets(context.Background(), "demo", bundle)
	if err != nil {
		t.Fatalf("second UploadAssets failed: %v", err)
	}
	if res2.JWT != "dedup-completion-jwt" || res2.UploadedFiles != 0 || res2.ReusedFiles != 2 {
		t.Fatalf("unexpected dedup upload result: %+v", res2)
	}
}

func TestUploadWorkerMetadataAndMigrations(t *testing.T) {
	var capturedMeta map[string]any
	var capturedModule string
	var capturedModuleCT, capturedInherit string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct-1/workers/services/my-worker":
			cfOK(w, map[string]any{
				"default_environment": map[string]any{
					"script": map[string]any{"migration_tag": "v1"},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acct-1/workers/scripts/my-worker":
			capturedInherit = r.URL.Query().Get("bindings_inherit")
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				t.Errorf("parse multipart: %v", err)
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("next part: %v", err)
					break
				}
				b, _ := io.ReadAll(p)
				switch p.FormName() {
				case "metadata":
					if err := json.Unmarshal(b, &capturedMeta); err != nil {
						t.Errorf("unmarshal metadata: %v", err)
					}
				case "worker.js":
					capturedModule = string(b)
					capturedModuleCT = p.Header.Get("Content-Type")
				}
			}
			cfOK(w, map[string]string{"id": "my-worker", "etag": "etag-1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	keepVars := true
	cfg := &config.WorkerConfig{
		Name:              "my-worker",
		Main:              "index.js",
		CompatibilityDate: "2026-12-16",
		KeepVars:          &keepVars,
		Secrets:           []string{"EXISTING", "SUPPLIED"},
		Vars:              map[string]string{"ENV": "prod"},
		Assets: &config.AssetsConfig{
			Directory:        "./public",
			Binding:          "ASSETS",
			NotFoundHandling: "404-page",
			RunWorkerFirst:   config.RunWorkerFirstPatterns([]string{"/api/*"}),
		},
		D1Databases:    []config.D1Binding{{Binding: "DB", DatabaseID: "d1-uuid"}},
		R2Buckets:      []config.R2Binding{{Binding: "FILES", BucketName: "bkt"}},
		KVNamespaces:   []config.KVBinding{{Binding: "KV", ID: "kv-id"}},
		DurableObjects: []config.DurableObjectBinding{{Name: "DO", ClassName: "MyDO", ScriptName: "my-worker"}},
		SendEmail:      []config.SendEmailBinding{{Name: "MAIL", AllowedSenderAddresses: []string{"a@b.no"}}},
		RateLimits:     []config.RateLimitBinding{{Name: "RL", NamespaceID: "100", Simple: config.RateLimitSimple{Limit: 10, Period: 60}}},
		Services:       []config.ServiceBinding{{Binding: "SVC", Service: "other"}},
		Images:         &config.ImagesBinding{Binding: "IMAGES"},
		Migrations: []config.MigrationConfig{
			{Tag: "v1", NewSQLiteClasses: []string{"OldDO"}},
			{Tag: "v2", NewSQLiteClasses: []string{"MyDO"}},
		},
	}

	client := &cfapi.Client{BaseURL: srv.URL, APIToken: "tok", AccountID: "acct-1"}
	res, err := client.UploadWorker(context.Background(), cfapi.UploadWorkerRequest{
		Config: cfg,
		Bundle: &bundler.Result{
			MainModule: "worker.js",
			Modules: []bundler.Module{{
				Name:        "worker.js",
				ContentType: "application/javascript+module",
				Content:     []byte(`export default { fetch() { return new Response("ok"); } };`),
			}},
		},
		Assets:    &assets.Bundle{Headers: "/*\n  X-Test: 1\n"},
		AssetsJWT: "jwt-final",
		Secrets:   map[string]string{"SUPPLIED": "value"},
	})
	if err != nil {
		t.Fatalf("UploadWorker failed: %v", err)
	}
	if res.ETag != "etag-1" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if capturedModuleCT != "application/javascript+module" || !strings.Contains(capturedModule, "export default") {
		t.Fatalf("unexpected module upload: ct=%q body=%q", capturedModuleCT, capturedModule)
	}

	// Verify keep_bindings preserves secrets AND vars.
	kb, _ := json.Marshal(capturedMeta["keep_bindings"])
	if string(kb) != `["plain_text","json","secret_text","secret_key"]` {
		t.Fatalf("unexpected keep_bindings: %s", kb)
	}

	// Declared secrets are inherited strictly unless this deploy supplies them.
	if capturedInherit != "strict" {
		t.Fatalf("expected bindings_inherit=strict, got %q", capturedInherit)
	}
	types := map[string]string{}
	for _, b := range capturedMeta["bindings"].([]any) {
		m := b.(map[string]any)
		types[m["name"].(string)] += m["type"].(string)
	}
	if types["EXISTING"] != "inherit" || types["SUPPLIED"] != "secret_text" {
		t.Fatalf("unexpected secret bindings: %v", types)
	}

	// Verify migrations skipped v1 (already applied) and only uploaded v2 with old_tag=v1.
	mig, ok := capturedMeta["migrations"].(map[string]any)
	if !ok || mig["old_tag"] != "v1" || mig["new_tag"] != "v2" {
		t.Fatalf("unexpected migrations payload: %+v", capturedMeta["migrations"])
	}
	steps := mig["steps"].([]any)
	if len(steps) != 1 {
		t.Fatalf("expected 1 unapplied migration step, got %d", len(steps))
	}

	// Verify assets jwt + _headers included.
	assetsMeta := capturedMeta["assets"].(map[string]any)
	if assetsMeta["jwt"] != "jwt-final" {
		t.Fatalf("missing assets jwt")
	}
	assetCfg := assetsMeta["config"].(map[string]any)
	if assetCfg["_headers"] != "/*\n  X-Test: 1\n" {
		t.Fatalf("missing _headers in assets config: %+v", assetCfg)
	}
}

func TestSubdomainDomainsRoutesCronsSecretsAndTurnstile(t *testing.T) {
	var subdomainHeader string
	var createdRoutes []string
	var putDomains []string
	var updatedTurnstile map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct-1/workers/scripts/w/subdomain":
			subdomainHeader = r.Header.Get("Cloudflare-Workers-Script-Api-Date")
			cfOK(w, map[string]bool{"enabled": false, "previews_enabled": false})

		case r.Method == http.MethodGet && r.URL.Path == "/zones":
			name := r.URL.Query().Get("name")
			if name == "eteo.no" {
				cfOK(w, []map[string]string{{"id": "zone-eteo", "name": "eteo.no"}})
			} else {
				cfOK(w, []map[string]string{})
			}

		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acct-1/workers/scripts/w/domains/records":
			var body struct {
				Origins []struct {
					Hostname string `json:"hostname"`
				} `json:"origins"`
			}
			_ = json.UnmarshalRead(r.Body, &body)
			for _, o := range body.Origins {
				putDomains = append(putDomains, o.Hostname)
			}
			cfOK(w, []any{})

		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone-eteo/workers/routes":
			cfOK(w, []map[string]string{{"id": "r1", "pattern": "eteo.no/*", "script": "w"}})

		case r.Method == http.MethodPost && r.URL.Path == "/zones/zone-eteo/workers/routes":
			var body map[string]string
			_ = json.UnmarshalRead(r.Body, &body)
			createdRoutes = append(createdRoutes, body["pattern"])
			cfOK(w, map[string]string{"id": "r2", "pattern": body["pattern"], "script": body["script"]})

		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acct-1/workers/scripts/w/schedules":
			cfOK(w, map[string]any{"schedules": []any{}})

		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct-1/workers/scripts/w/secrets":
			cfOK(w, []map[string]string{{"name": "API_KEY", "type": "secret_text"}})

		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acct-1/workers/scripts/w/secrets":
			cfOK(w, map[string]string{"name": "API_KEY", "type": "secret_text"})

		case r.Method == http.MethodDelete && r.URL.Path == "/accounts/acct-1/workers/scripts/w/secrets/API_KEY":
			cfOK(w, nil)

		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct-1/challenges/widgets/0xSITE":
			cfOK(w, map[string]any{
				"sitekey": "0xSITE",
				"secret":  "0xSECRET",
				"name":    "forms",
				"mode":    "managed",
				"domains": []string{"reai.no"},
				"region":  "world",
			})

		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acct-1/challenges/widgets/0xSITE":
			_ = json.UnmarshalRead(r.Body, &updatedTurnstile)
			cfOK(w, map[string]any{
				"sitekey": "0xSITE",
				"secret":  "0xSECRET",
				"name":    "forms",
				"mode":    updatedTurnstile["mode"],
				"domains": updatedTurnstile["domains"],
			})

		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := &cfapi.Client{BaseURL: srv.URL, APIToken: "tok", AccountID: "acct-1"}
	ctx := context.Background()

	if _, err := client.SetSubdomain(ctx, "w", false, nil); err != nil {
		t.Fatal(err)
	}
	if subdomainHeader != "2025-08-01" {
		t.Fatalf("expected Cloudflare-Workers-Script-Api-Date=2025-08-01, got %q", subdomainHeader)
	}

	if err := client.SyncCustomDomains(ctx, "w", []string{"app.eteo.no"}); err != nil {
		t.Fatal(err)
	}
	if len(putDomains) != 1 || putDomains[0] != "app.eteo.no" {
		t.Fatalf("unexpected custom domains: %v", putDomains)
	}

	// Routes: eteo.no/* already exists for w (skipped), app.eteo.no/tests/* created.
	synced, err := client.SyncRoutes(ctx, "w", []config.RouteConfig{
		{Pattern: "eteo.no/*", ZoneName: "eteo.no"},
		{Pattern: "app.eteo.no/tests/*", ZoneName: "eteo.no"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(synced) != 2 || len(createdRoutes) != 1 || createdRoutes[0] != "app.eteo.no/tests/*" {
		t.Fatalf("unexpected routes sync: synced=%v created=%v", synced, createdRoutes)
	}

	if err := client.SyncCrons(ctx, "w", []string{"*/5 * * * *"}); err != nil {
		t.Fatal(err)
	}

	secrets, err := client.ListSecrets(ctx, "w")
	if err != nil || len(secrets) != 1 || secrets[0].Name != "API_KEY" {
		t.Fatalf("ListSecrets failed: %v %+v", err, secrets)
	}
	if err := client.PutSecret(ctx, "w", "API_KEY", "val"); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteSecret(ctx, "w", "API_KEY"); err != nil {
		t.Fatal(err)
	}

	// Turnstile ensure-domain adds fiai.no and enforces invisible mode.
	widget, changed, err := client.EnsureTurnstileDomain(ctx, "0xSITE", "fiai.no", true)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || widget.Mode != "invisible" || !widget.DomainAuthorized("fiai.no") || widget.Secret != "0xSECRET" {
		t.Fatalf("unexpected turnstile result: changed=%v widget=%+v", changed, widget)
	}
}

func TestUnreadableSuccessIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>login</html>"))
	}))
	defer srv.Close()
	client := &cfapi.Client{BaseURL: srv.URL, APIToken: "t", AccountID: "acct"}
	if err := client.SyncCrons(t.Context(), "demo", nil); err == nil {
		t.Fatal("a response that is not Cloudflare's envelope must not count as success")
	}
}

func TestRateLimitedCallIsRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"result":null}`))
	}))
	defer srv.Close()
	client := &cfapi.Client{BaseURL: srv.URL, APIToken: "t", AccountID: "acct"}
	if err := client.SyncCrons(t.Context(), "demo", nil); err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
