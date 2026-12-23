package bundler_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beint-no/sky/internal/bundler"
	"github.com/beint-no/sky/pkg/config"
)

func TestBundleTypeScriptAndAssetsOnly(t *testing.T) {
	dir := t.TempDir()
	helper := `export function greet(name: string): string { return "hello " + name; }`
	main := `
import { greet } from "./helper";
import msg from "./msg.txt";
import { EmailMessage } from "cloudflare:email";

export class MyDO {
  fetch() { return new Response(greet("world") + msg + typeof EmailMessage); }
}

export default {
  async fetch() {
    return new Response(greet("sky"));
  }
};
`
	if err := os.WriteFile(filepath.Join(dir, "helper.ts"), []byte(helper), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "msg.txt"), []byte("!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.ts"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.WorkerConfig{
		Dir:  dir,
		Name: "test-worker",
		Main: "index.ts",
	}
	res, err := bundler.Bundle(cfg, bundler.Options{})
	if err != nil {
		t.Fatalf("Bundle failed: %v", err)
	}
	if res.AssetsOnly || res.MainModule != "worker.js" || len(res.Modules) != 1 {
		t.Fatalf("unexpected bundle result: %+v", res)
	}
	code := string(res.Modules[0].Content)
	if !strings.Contains(code, `from "cloudflare:email"`) {
		t.Fatalf("expected cloudflare:email to remain external, got:\n%s", code)
	}
	if !strings.Contains(code, "MyDO") || !strings.Contains(code, "export {") {
		t.Fatalf("expected MyDO export preserved, got:\n%s", code)
	}
	if res.TotalBytes == 0 || res.GzipBytes == 0 {
		t.Fatalf("expected non-zero bundle sizes")
	}

	// Assets-only worker.
	assetsOnlyCfg := &config.WorkerConfig{
		Dir:    dir,
		Name:   "static-only",
		Assets: &config.AssetsConfig{Directory: "./public"},
	}
	res2, err := bundler.Bundle(assetsOnlyCfg, bundler.Options{})
	if err != nil {
		t.Fatalf("assets-only Bundle failed: %v", err)
	}
	if !res2.AssetsOnly || len(res2.Modules) != 0 {
		t.Fatalf("expected AssetsOnly result, got %+v", res2)
	}
}

func TestWorkspaceBundleCorpus(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping workspace bundle corpus test in -short mode")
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

	var bundled, assetsOnly, missingExternal int
	for _, dir := range dirs {
		rel, _ := filepath.Rel(workspaceRoot, dir)
		cfg, err := config.Load(dir, config.LoadOptions{})
		if err != nil {
			t.Errorf("Load(%s) failed: %v", rel, err)
			continue
		}
		if cfg.HasWorkerScript() {
			if _, statErr := os.Stat(cfg.MainAbs()); statErr != nil {
				// Template repos might reference entrypoints not yet scaffolded.
				if strings.Contains(rel, "templates/") {
					continue
				}
				t.Errorf("%s: entrypoint missing: %s", rel, cfg.Main)
				continue
			}
		}
		res, err := bundler.Bundle(cfg, bundler.Options{})
		if err != nil {
			// If a repo declares npm runtime dependencies (like postal-mime / fflate) without node_modules installed locally, note it clearly.
			if strings.Contains(err.Error(), "Could not resolve") {
				if _, nmErr := os.Stat(filepath.Join(dir, "node_modules")); nmErr != nil {
					t.Logf("NOTE %s needs runtime npm deps installed (no node_modules): %v", rel, err)
					missingExternal++
					continue
				}
			}
			t.Errorf("Bundle(%s) failed: %v", rel, err)
			continue
		}
		if res.AssetsOnly {
			assetsOnly++
		} else {
			bundled++
		}
	}
	t.Logf("Workspace bundle corpus: %d bundled scripts, %d assets-only, %d skipped (missing runtime node_modules), total=%d",
		bundled, assetsOnly, missingExternal, len(dirs))
}
