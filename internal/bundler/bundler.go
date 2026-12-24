package bundler

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/evanw/esbuild/pkg/api"

	"github.com/beint-no/sky/pkg/config"
)

// Module represents a single compiled Worker module ready for upload.
type Module struct {
	Name        string // Module name in Worker multipart upload, e.g. "worker.js"
	ContentType string // MIME type, e.g. "application/javascript+module" or "application/wasm"
	Content     []byte
}

// Result is the output of bundling a Worker project.
type Result struct {
	AssetsOnly bool
	MainModule string
	Modules    []Module
	Warnings   []string
	TotalBytes int
	GzipBytes  int
}

// Options configures bundling behavior.
type Options struct {
	Minify    bool
	SourceMap bool
}

// Bundle compiles the Worker entrypoint configured in cfg into in-memory ESM
// modules using the embedded Go esbuild API. Zero Node.js or external binaries
// are invoked.
func Bundle(cfg *config.WorkerConfig, opts Options) (*Result, error) {
	if !cfg.HasWorkerScript() {
		return &Result{AssetsOnly: true}, nil
	}

	mainAbs := cfg.MainAbs()
	info, err := os.Stat(mainAbs)
	if err != nil {
		return nil, fmt.Errorf("entrypoint %q not found: %w", cfg.Main, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("entrypoint %q is a directory", cfg.Main)
	}

	// Support explicit no_bundle mode.
	if cfg.NoBundle != nil && *cfg.NoBundle {
		data, err := os.ReadFile(mainAbs)
		if err != nil {
			return nil, fmt.Errorf("read entrypoint %q: %w", cfg.Main, err)
		}
		name := filepath.Base(mainAbs)
		mod := Module{
			Name:        name,
			ContentType: "application/javascript+module",
			Content:     data,
		}
		modules := []Module{mod}
		sourceMap, err := prebuiltSourceMap(mainAbs, data)
		if err != nil {
			return nil, err
		}
		if sourceMap != nil {
			modules = append(modules, *sourceMap)
		}
		return finalizeResult(name, modules, nil), nil
	}

	minify := opts.Minify
	if cfg.Minify != nil && *cfg.Minify {
		minify = true
	}

	var imported []Module
	outDir := filepath.Join(cfg.Dir, ".sky-virtual-out")
	sourcemap := api.SourceMapNone
	if opts.SourceMap {
		sourcemap = api.SourceMapLinked
	}

	buildOpts := api.BuildOptions{
		EntryPoints:       []string{mainAbs},
		AbsWorkingDir:     cfg.Dir,
		Outdir:            outDir,
		EntryNames:        "worker",
		Bundle:            true,
		Write:             false,
		Format:            api.FormatESModule,
		Platform:          api.PlatformBrowser,
		Conditions:        []string{"workerd", "worker", "browser"},
		Target:            api.ES2024,
		External:          []string{"cloudflare:*", "node:*"},
		KeepNames:         true,
		MinifyWhitespace:  minify,
		MinifyIdentifiers: minify,
		MinifySyntax:      minify,
		Sourcemap:         sourcemap,
		Define: map[string]string{
			"process.env.NODE_ENV":            `"production"`,
			"global.process.env.NODE_ENV":     `"production"`,
			"globalThis.process.env.NODE_ENV": `"production"`,
		},
		Plugins: []api.Plugin{moduleImports(&imported)},
		Loader: map[string]api.Loader{
			".js":   api.LoaderJS,
			".mjs":  api.LoaderJS,
			".cjs":  api.LoaderJS,
			".jsx":  api.LoaderJSX,
			".ts":   api.LoaderTS,
			".mts":  api.LoaderTS,
			".tsx":  api.LoaderTSX,
			".json": api.LoaderJSON,
			".txt":  api.LoaderText,
			".html": api.LoaderText,
			".sql":  api.LoaderText,
		},
	}

	res := api.Build(buildOpts)
	if len(res.Errors) > 0 {
		msgs := make([]string, 0, len(res.Errors))
		for _, e := range res.Errors {
			if e.Location != nil {
				msgs = append(msgs, fmt.Sprintf("%s:%d:%d: %s", e.Location.File, e.Location.Line, e.Location.Column, e.Text))
			} else {
				msgs = append(msgs, e.Text)
			}
		}
		return nil, fmt.Errorf("esbuild bundle failed:\n%s", strings.Join(msgs, "\n"))
	}

	var warnings []string
	for _, w := range res.Warnings {
		if w.Location != nil {
			warnings = append(warnings, fmt.Sprintf("%s:%d:%d: %s", w.Location.File, w.Location.Line, w.Location.Column, w.Text))
		} else {
			warnings = append(warnings, w.Text)
		}
	}

	if len(res.OutputFiles) == 0 {
		return nil, errors.New("esbuild produced no output files")
	}

	modules := make([]Module, 0, len(res.OutputFiles))
	mainName := ""
	for _, f := range res.OutputFiles {
		rel, err := filepath.Rel(outDir, f.Path)
		if err != nil {
			rel = filepath.Base(f.Path)
		}
		rel = filepath.ToSlash(rel)
		ct := moduleContentType(rel)
		if rel == "worker.js" {
			mainName = rel
		}
		modules = append(modules, Module{
			Name:        rel,
			ContentType: ct,
			Content:     f.Contents,
		})
	}
	if mainName == "" {
		mainName = modules[0].Name
	}

	return finalizeResult(mainName, append(modules, imported...), warnings), nil
}

// RunBuildCommand runs the configuration's build.command in the Worker's directory.
func RunBuildCommand(ctx context.Context, cfg *config.WorkerConfig) error {
	if cfg.BuildCommand == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", cfg.BuildCommand)
	cmd.Dir, cmd.Stdout, cmd.Stderr = cfg.Dir, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build command %q: %w", cfg.BuildCommand, err)
	}
	return nil
}

var sourceMapComment = regexp.MustCompile(`(?m)^//# sourceMappingURL=(\S+)\s*\z`)

// prebuiltSourceMap returns the source map a prebuilt entrypoint links to when it
// sits next to the entrypoint, so production stack traces stay readable.
func prebuiltSourceMap(mainAbs string, script []byte) (*Module, error) {
	match := sourceMapComment.FindSubmatch(script)
	if match == nil {
		return nil, nil
	}
	name := string(match[1])
	if name != filepath.Base(name) || filepath.Ext(name) != ".map" {
		return nil, nil
	}
	content, err := os.ReadFile(filepath.Join(filepath.Dir(mainAbs), name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read source map %q: %w", name, err)
	}
	return &Module{Name: name, ContentType: "application/source-map", Content: content}, nil
}

// moduleImports uploads .wasm and .bin imports as separate modules, which is the
// only way the Workers runtime loads them.
func moduleImports(modules *[]Module) api.Plugin {
	return api.Plugin{Name: "modules", Setup: func(build api.PluginBuild) {
		var mu sync.Mutex
		build.OnResolve(api.OnResolveOptions{Filter: `\.(wasm(\?module)?|bin)$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if args.PluginData != nil {
				return api.OnResolveResult{}, nil
			}
			resolved := build.Resolve(strings.TrimSuffix(args.Path, "?module"), api.ResolveOptions{
				Importer: args.Importer, ResolveDir: args.ResolveDir, Kind: args.Kind, PluginData: true,
			})
			if len(resolved.Errors) > 0 {
				return api.OnResolveResult{Errors: resolved.Errors}, nil
			}
			content, err := os.ReadFile(resolved.Path)
			if err != nil {
				return api.OnResolveResult{}, err
			}
			name := fmt.Sprintf("%x-%s", sha256.Sum256(content), filepath.Base(resolved.Path))[56:]
			mu.Lock()
			defer mu.Unlock()
			if !slices.ContainsFunc(*modules, func(m Module) bool { return m.Name == name }) {
				*modules = append(*modules, Module{Name: name, ContentType: moduleContentType(name), Content: content})
			}
			return api.OnResolveResult{Path: "./" + name, External: true}, nil
		})
	}}
}

func finalizeResult(mainName string, modules []Module, warnings []string) *Result {
	var total int
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	for _, m := range modules {
		if m.ContentType == "application/source-map" {
			continue
		}
		total += len(m.Content)
		_, _ = gz.Write(m.Content)
	}
	_ = gz.Close()

	return &Result{
		MainModule: mainName,
		Modules:    modules,
		Warnings:   warnings,
		TotalBytes: total,
		GzipBytes:  gzBuf.Len(),
	}
}

func moduleContentType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".js", ".mjs":
		return "application/javascript+module"
	case ".wasm":
		return "application/wasm"
	case ".map":
		return "application/source-map"
	case ".txt", ".html", ".sql":
		return "text/plain"
	default:
		return "application/octet-stream"
	}
}
