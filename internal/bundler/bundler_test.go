package bundler_test

import (
	"bytes"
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

func TestWasmUploadsAsSeparateModule(t *testing.T) {
	dir := t.TempDir()
	wasm := []byte("\x00asm\x01\x00\x00\x00")
	if err := os.WriteFile(filepath.Join(dir, "add.wasm"), wasm, 0o644); err != nil {
		t.Fatal(err)
	}
	main := `import add from "./add.wasm"; export default { fetch() { return new Response(process.env.NODE_ENV + (add instanceof WebAssembly.Module)); } };`
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := bundler.Bundle(&config.WorkerConfig{Dir: dir, Name: "w", Main: "index.js"}, bundler.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Modules) != 2 || res.Modules[1].ContentType != "application/wasm" || !bytes.Equal(res.Modules[1].Content, wasm) {
		t.Fatalf("expected a separate wasm module, got %+v", res.Modules)
	}
	code := string(res.Modules[0].Content)
	if !strings.Contains(code, `from "./`+res.Modules[1].Name+`"`) || strings.Contains(code, "process.env") {
		t.Fatalf("unexpected bundle:\n%s", code)
	}
}

func TestPrebuiltWorkerKeepsLinkedSourceMap(t *testing.T) {
	noBundle := true
	for _, tc := range []struct {
		name, comment string
		modules       int
	}{
		{"linked", "//# sourceMappingURL=worker.js.map\n", 2},
		{"missing", "//# sourceMappingURL=other.js.map\n", 1},
		{"outside the folder", "//# sourceMappingURL=../worker.js.map\n", 1},
		{"none", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "export default {};\n" + tc.comment
			if err := os.WriteFile(filepath.Join(dir, "worker.js"), []byte(script), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "worker.js.map"), []byte(`{"version":3}`), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := bundler.Bundle(&config.WorkerConfig{Dir: dir, Main: "worker.js", NoBundle: &noBundle}, bundler.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Modules) != tc.modules || res.MainModule != "worker.js" || string(res.Modules[0].Content) != script {
				t.Fatalf("got %d modules, main %q", len(res.Modules), res.MainModule)
			}
			if tc.modules == 2 && (res.Modules[1].Name != "worker.js.map" || res.Modules[1].ContentType != "application/source-map") {
				t.Fatalf("unexpected source map module %+v", res.Modules[1])
			}
		})
	}
}
