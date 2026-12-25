package assets

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"lukechampine.com/blake3"

	"github.com/beint-no/sky/internal/parallel"
)

const (
	// MaxAssetSize is Cloudflare Workers Static Assets' per-file limit (25 MiB).
	MaxAssetSize = 25 * 1024 * 1024

	assetsIgnoreFilename = ".assetsignore"
	headersFilename      = "_headers"
	redirectsFilename    = "_redirects"
	legacyWorkerJS       = "_worker.js"
)

// ManifestEntry is the per-file payload expected by Cloudflare's
// /assets-upload-session endpoint.
type ManifestEntry struct {
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}

// File represents a discovered static asset file ready for manifest & upload.
type File struct {
	// Path is the URL-normalized path starting with "/", e.g. "/index.html".
	Path        string
	AbsPath     string
	Hash        string
	Size        int64
	ContentType string
}

// Bundle contains the full static assets manifest and optional root metadata files.
type Bundle struct {
	Dir       string
	Files     []File
	ByHash    map[string]File
	Manifest  map[string]ManifestEntry
	Headers   string
	Redirects string
}

// Hash computes Cloudflare Workers Static Assets' exact content hash:
// BLAKE3(base64(content) + extWithoutLeadingDot) truncated to 32 hex chars (16 bytes).
// Verified directly against Wrangler's src/asset-hash.ts.
func Hash(content []byte, filename string) string {
	h := blake3.New(32, nil)
	encoded := base64.StdEncoding.AppendEncode(nil, content)
	_, _ = h.Write(append(encoded, strings.TrimPrefix(nodeExtname(filename), ".")...))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// nodeExtname matches Node.js path.extname() behavior identically, including
// dotfiles like ".htaccess" returning "".
func nodeExtname(p string) string {
	base := path.Base(filepath.ToSlash(p))
	idx := strings.LastIndexByte(base, '.')
	if idx <= 0 {
		return ""
	}
	return base[idx:]
}

// Scan walks dir, applies .assetsignore rules (plus built-in exclusions for
// /.assetsignore, /_headers, /_redirects), reads optional _headers/_redirects
// contents, and computes Cloudflare-compatible BLAKE3 hashes for all assets.
func Scan(dir string) (*Bundle, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, fmt.Errorf("assets directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("assets path %q is not a directory", dir)
	}

	matcher, hasIgnoreFile, err := loadIgnoreMatcher(absDir)
	if err != nil {
		return nil, err
	}

	headersContent, err := readOptionalFile(filepath.Join(absDir, headersFilename))
	if err != nil {
		return nil, err
	}
	redirectsContent, err := readOptionalFile(filepath.Join(absDir, redirectsFilename))
	if err != nil {
		return nil, err
	}

	bundle := &Bundle{
		Dir:       absDir,
		ByHash:    make(map[string]File),
		Manifest:  make(map[string]ManifestEntry),
		Headers:   headersContent,
		Redirects: redirectsContent,
	}

	err = filepath.WalkDir(absDir, func(fullPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fullPath == absDir {
			return nil
		}
		rel, err := filepath.Rel(absDir, fullPath)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)

		if d.IsDir() {
			if matcher.ignored(relSlash, true) {
				return filepath.SkipDir
			}
			return nil
		}

		// Match Wrangler: skip symlinks.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if matcher.ignored(relSlash, false) {
			return nil
		}

		if relSlash == legacyWorkerJS {
			msg := `found "_worker.js" in assets directory; legacy Pages _worker.js is not supported for Workers Static Assets`
			if !hasIgnoreFile {
				msg += ` (add "_worker.js" to .assetsignore if intentional)`
			}
			return errors.New(msg)
		}

		fi, err := d.Info()
		if err != nil {
			return err
		}
		if fi.Size() > MaxAssetSize {
			return fmt.Errorf("asset %q is %d bytes, exceeding Cloudflare's 25 MiB per-asset limit", relSlash, fi.Size())
		}

		bundle.Files = append(bundle.Files, File{
			Path:        "/" + relSlash,
			AbsPath:     fullPath,
			ContentType: ContentType(fullPath),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	if err := parallel.Each(runtime.GOMAXPROCS(0), len(bundle.Files), func(i int) error {
		f := &bundle.Files[i]
		content, err := os.ReadFile(f.AbsPath)
		if err != nil {
			return fmt.Errorf("read asset %q: %w", f.Path, err)
		}
		f.Hash, f.Size = Hash(content, f.Path), int64(len(content))
		return nil
	}); err != nil {
		return nil, err
	}

	slices.SortFunc(bundle.Files, func(a, b File) int {
		return strings.Compare(a.Path, b.Path)
	})
	for _, f := range bundle.Files {
		bundle.Manifest[f.Path] = ManifestEntry{Hash: f.Hash, Size: f.Size}
		if _, exists := bundle.ByHash[f.Hash]; !exists {
			bundle.ByHash[f.Hash] = f
		}
	}
	return bundle, nil
}

func readOptionalFile(p string) (string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

// ContentType determines the HTTP Content-Type header for a static asset,
// matching Wrangler's MIME mapping (including `; charset=utf-8` for `text/*`
// and `"application/null"` when unknown).
func ContentType(filePath string) string {
	ext := strings.ToLower(nodeExtname(filePath))
	if ext == "" {
		return "application/null"
	}
	if ct, ok := builtinMIME[ext]; ok {
		return ct
	}
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		return "application/null"
	}
	if strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "charset=") {
		ct += "; charset=utf-8"
	}
	return ct
}

var builtinMIME = map[string]string{
	".html":        "text/html; charset=utf-8",
	".htm":         "text/html; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".cjs":         "text/javascript; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".webmanifest": "application/manifest+json",
	".xml":         "application/xml",
	".rss":         "application/rss+xml",
	".atom":        "application/atom+xml",
	".svg":         "image/svg+xml",
	".avif":        "image/avif",
	".webp":        "image/webp",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".ico":         "image/vnd.microsoft.icon",
	".woff2":       "font/woff2",
	".woff":        "font/woff",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".eot":         "application/vnd.ms-fontobject",
	".pdf":         "application/pdf",
	".txt":         "text/plain; charset=utf-8",
	".md":          "text/markdown; charset=utf-8",
	".csv":         "text/csv; charset=utf-8",
	".ics":         "text/calendar; charset=utf-8",
	".wasm":        "application/wasm",
	".mp4":         "video/mp4",
	".webm":        "video/webm",
	".mp3":         "audio/mpeg",
	".ogg":         "audio/ogg",
	".wav":         "audio/wav",
	".zip":         "application/zip",
	".gz":          "application/gzip",
	".br":          "application/brotli",
	".yaml":        "text/yaml; charset=utf-8",
	".yml":         "text/yaml; charset=utf-8",
	".toml":        "application/toml",
}

// =============================================================================
// .assetsignore (gitignore-compatible pattern matcher)
// =============================================================================

type ignoreRule struct {
	negate  bool
	dirOnly bool
	re      *regexp.Regexp
}

type ignoreMatcher struct {
	rules []ignoreRule
}

func loadIgnoreMatcher(dir string) (*ignoreMatcher, bool, error) {
	patterns := []string{
		"/" + assetsIgnoreFilename,
		"/" + redirectsFilename,
		"/" + headersFilename,
	}

	hasFile := false
	ignorePath := filepath.Join(dir, assetsIgnoreFilename)
	data, err := os.ReadFile(ignorePath)
	if err == nil {
		if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
			return nil, false, fmt.Errorf("invalid %s: must be valid UTF-8 without NUL bytes", ignorePath)
		}
		hasFile = true
		for line := range strings.SplitSeq(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			patterns = append(patterns, line)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}

	m := &ignoreMatcher{}
	for _, raw := range patterns {
		if rule, ok := compileIgnoreRule(raw); ok {
			m.rules = append(m.rules, rule)
		}
	}
	return m, hasFile, nil
}

func compileIgnoreRule(line string) (ignoreRule, bool) {
	line = strings.TrimPrefix(line, "\uFEFF")
	line = strings.TrimRight(line, " \t")
	if line == "" || strings.HasPrefix(line, "#") {
		return ignoreRule{}, false
	}

	negate := false
	if strings.HasPrefix(line, "!") {
		negate = true
		line = line[1:]
	} else if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
		line = line[1:]
	}
	if line == "" {
		return ignoreRule{}, false
	}

	dirOnly := false
	if strings.HasSuffix(line, "/") {
		dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	if line == "" {
		return ignoreRule{}, false
	}

	anchored := strings.HasPrefix(line, "/")
	line = strings.TrimPrefix(line, "/")
	hasSlash := strings.Contains(line, "/")

	var regexStr strings.Builder
	if anchored || hasSlash {
		regexStr.WriteString("^")
	} else {
		regexStr.WriteString("(?:^|/)")
	}

	for i := 0; i < len(line); {
		if i+1 < len(line) && line[i] == '*' && line[i+1] == '*' {
			if i+2 < len(line) && line[i+2] == '/' {
				regexStr.WriteString("(?:.*/)?")
				i += 3
				continue
			}
			regexStr.WriteString(".*")
			i += 2
			continue
		}
		switch line[i] {
		case '*':
			regexStr.WriteString("[^/]*")
		case '?':
			regexStr.WriteString("[^/]")
		default:
			regexStr.WriteString(regexp.QuoteMeta(line[i : i+1]))
		}
		i++
	}
	// A rule matches the path itself or anything nested beneath it.
	regexStr.WriteString("(?:$|/)")

	re, err := regexp.Compile(regexStr.String())
	if err != nil {
		return ignoreRule{}, false
	}
	return ignoreRule{negate: negate, dirOnly: dirOnly, re: re}, true
}

func (m *ignoreMatcher) ignored(relPath string, isDir bool) bool {
	ignored := false
	for _, rule := range m.rules {
		if rule.dirOnly && !isDir {
			// A dir-only rule still ignores files nested inside that directory.
			if idx := strings.LastIndexByte(relPath, '/'); idx > 0 {
				if rule.re.MatchString(relPath[:idx]) {
					ignored = !rule.negate
				}
			}
			continue
		}
		if rule.re.MatchString(relPath) {
			ignored = !rule.negate
		}
	}
	return ignored
}
