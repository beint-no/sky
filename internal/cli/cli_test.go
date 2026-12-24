package cli_test

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beint-no/sky/internal/cli"
)

func TestCLIInspectBundleAndDryRunDeploy(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "public"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "public", "index.html"), []byte("<h1>Hi</h1>"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "worker.js"), []byte(`export default { fetch() { return new Response("ok"); } };`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sky.toml"), []byte(`
name = "cli-test-worker"
main = "worker.js"
compatibility_date = "2026-12-16"
workers_dev = true
[assets]
directory = "./public"
binding = "ASSETS"
`), 0o644)

	// 1. sky version
	var out, errOut bytes.Buffer
	if code := cli.Run([]string{"version"}, nil, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "sky ") {
		t.Fatalf("version failed: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	// 2. sky inspect <dir> --json (flags after positional arg!)
	out.Reset()
	errOut.Reset()
	if code := cli.Run([]string{"inspect", dir, "--json"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("inspect failed: code=%d err=%q", code, errOut.String())
	}
	var inspected map[string]any
	if err := json.Unmarshal(out.Bytes(), &inspected); err != nil || inspected["name"] != "cli-test-worker" {
		t.Fatalf("unexpected inspect output: %q (%v)", out.String(), err)
	}

	// 3. sky bundle <dir> --out <file> --json
	outPath := filepath.Join(t.TempDir(), "out.js")
	out.Reset()
	errOut.Reset()
	if code := cli.Run([]string{"bundle", dir, "--out", outPath, "--json"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("bundle failed: code=%d err=%q", code, errOut.String())
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("expected bundled output file at %s: %v", outPath, err)
	}

	// 4. sky deploy <dir> --dry-run --json
	out.Reset()
	errOut.Reset()
	if code := cli.Run([]string{"deploy", dir, "--dry-run", "--json"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("dry-run deploy failed: code=%d err=%q", code, errOut.String())
	}
	var deployed map[string]any
	if err := json.Unmarshal(out.Bytes(), &deployed); err != nil || deployed["dry_run"] != true {
		t.Fatalf("unexpected deploy dry-run output: %q (%v)", out.String(), err)
	}
}
