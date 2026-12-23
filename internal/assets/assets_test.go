package assets_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/beint-no/sky/internal/assets"
)

func TestHashMatchesWranglerSpec(t *testing.T) {
	// BLAKE3(base64("hello") + "txt")[:32]
	// base64("hello") = "aGVsbG8=" -> input = "aGVsbG8=txt"
	h1 := assets.Hash([]byte("hello"), "dir/hello.txt")
	h2 := assets.Hash([]byte("hello"), "other/name.txt")
	h3 := assets.Hash([]byte("hello"), "dir/hello.html")
	if len(h1) != 32 {
		t.Fatalf("expected 32 hex chars, got %d (%q)", len(h1), h1)
	}
	if h1 != h2 {
		t.Fatalf("same content & ext should match: %q vs %q", h1, h2)
	}
	if h1 == h3 {
		t.Fatalf("different extensions must produce different hashes")
	}
	// Dotfile has empty extension in Node path.extname(".htaccess") === "".
	hd1 := assets.Hash([]byte("abc"), ".htaccess")
	hd2 := assets.Hash([]byte("abc"), "NOEXT")
	if hd1 != hd2 {
		t.Fatalf("dotfile should hash with empty ext matching extensionless file: %q vs %q", hd1, hd2)
	}
}

func TestScanIgnoreAndMetadata(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("index.html", "<h1>Hi</h1>")
	mustWrite("sub/app.js", "console.log(1);")
	mustWrite("secret.map", "{}")
	mustWrite("ignored-dir/file.txt", "skip me")
	mustWrite("keep.map", "{}")
	mustWrite(".assetsignore", "*.map\n!keep.map\nignored-dir/\n")
	mustWrite("_headers", "/*\n  X-Frame-Options: DENY\n")
	mustWrite("_redirects", "/old /new 301\n")

	bundle, err := assets.Scan(dir)
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}

	if bundle.Headers != "/*\n  X-Frame-Options: DENY\n" {
		t.Fatalf("unexpected headers: %q", bundle.Headers)
	}
	if bundle.Redirects != "/old /new 301\n" {
		t.Fatalf("unexpected redirects: %q", bundle.Redirects)
	}

	if _, ok := bundle.Manifest["/index.html"]; !ok {
		t.Fatal("missing /index.html")
	}
	if _, ok := bundle.Manifest["/sub/app.js"]; !ok {
		t.Fatal("missing /sub/app.js")
	}
	if _, ok := bundle.Manifest["/keep.map"]; !ok {
		t.Fatal("expected negated !keep.map to be included")
	}
	for _, banned := range []string{"/.assetsignore", "/_headers", "/_redirects", "/secret.map", "/ignored-dir/file.txt"} {
		if _, ok := bundle.Manifest[banned]; ok {
			t.Fatalf("expected %s to be excluded from manifest", banned)
		}
	}
	if got := assets.ContentType("index.html"); got != "text/html; charset=utf-8" {
		t.Fatalf("unexpected ContentType for html: %q", got)
	}
	if got := assets.ContentType("README"); got != "application/null" {
		t.Fatalf("unexpected ContentType for unknown ext: %q", got)
	}
}
