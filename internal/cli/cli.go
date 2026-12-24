package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/beint-no/sky/internal/bundler"
	"github.com/beint-no/sky/internal/cfapi"
	"github.com/beint-no/sky/internal/deploy"
	"github.com/beint-no/sky/pkg/config"
)

// Version is updated for releases and checked by the release workflow.
var (
	Version  = "1.3.0"
	released = ""
)

// Run executes the sky CLI and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	sub := args[0]
	rest := args[1:]

	var err error
	switch sub {
	case "deploy":
		err = cmdDeploy(ctx, rest, stdout)
	case "bundle":
		err = cmdBundle(ctx, rest, stdout)
	case "inspect":
		err = cmdInspect(rest, stdout)
	case "secret", "secrets":
		err = cmdSecret(ctx, rest, stdin, stdout)
	case "turnstile":
		err = cmdTurnstile(ctx, rest, stdout)
	case "delete":
		err = cmdDelete(ctx, rest, stdout)
	case "doctor":
		err = cmdDoctor(ctx, rest, stdout)
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "sky %s\n", fullVersion())
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "sky: unknown command %q\n\n", sub)
		printUsage(stderr)
		return 2
	}

	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "sky %s: %v\n", sub, err)
		return 1
	}
	return 0
}

func fullVersion() string {
	if released == "true" {
		return Version
	}
	return Version + "-dev"
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `sky %s deploys Cloudflare Workers without Node

Usage:
  sky deploy [dir] [--dry-run] [--json] [--preview alias] [--message text] [--secrets-file path] [--skip-routes] [--minify] [--sourcemap]
  sky bundle [dir | entrypoint] [--out file] [--json] [--minify] [--sourcemap]
  sky inspect [dir] [--json]
  sky secret list [dir] [--name worker] [--json]
  sky secret put <KEY> [dir] [--name worker] [--value val]
  sky secret delete <KEY> [dir] [--name worker]
  sky turnstile get <sitekey> [--json]
  sky turnstile ensure-domain <sitekey> <domain> [--invisible=true] [--json]
  sky delete <worker-name> [--json]
  sky doctor [--json]
  sky version

Configs (first match): sky.toml, wrangler.jsonc, wrangler.json, wrangler.toml

Environment:
  CLOUDFLARE_API_TOKEN    Cloudflare API token (recommended)
  CLOUDFLARE_ACCOUNT_ID   Cloudflare account ID (auto-discovered if single account)
`, fullVersion())
}

// parseFlagsReordered allows flags to appear either before or after positional arguments
// (e.g., `sky deploy ./site --dry-run --json` works identically to `sky deploy --dry-run --json ./site`).
func parseFlagsReordered(fs *flag.FlagSet, args []string) error {
	boolFlags := make(map[string]bool)
	knownFlags := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) {
		knownFlags[f.Name] = true
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})

	var flagsPart, posPart []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posPart = append(posPart, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			name := strings.TrimLeft(a, "-")
			hasEq := strings.Contains(name, "=")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			flagsPart = append(flagsPart, a)
			if !hasEq && knownFlags[name] && !boolFlags[name] && i+1 < len(args) {
				i++
				flagsPart = append(flagsPart, args[i])
			}
		} else {
			posPart = append(posPart, a)
		}
	}
	return fs.Parse(append(flagsPart, posPart...))
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func cmdDeploy(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(stdout)
	dryRun := fs.Bool("dry-run", false, "bundle and validate without uploading to Cloudflare")
	asJSON := fs.Bool("json", false, "output structured JSON")
	minify := fs.Bool("minify", false, "minify Worker bundle")
	sourcemap := fs.Bool("sourcemap", false, "emit and upload Worker source map")
	secretsFile := fs.String("secrets-file", "", "JSON file of secret key/value pairs to bind atomically")

	skipRoutes := fs.Bool("skip-routes", false, "leave custom domains and zone routes as they are")
	preview := fs.String("preview", "", "upload an unpublished version with its own URL under this alias, such as pr-12")
	message := fs.String("message", "", "deployment message, such as a commit SHA")

	if err := parseFlagsReordered(fs, args); err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}

	res, err := deploy.Run(ctx, deploy.Options{
		Dir:         dir,
		DryRun:      *dryRun,
		Minify:      *minify,
		SourceMap:   *sourcemap,
		SecretsFile: *secretsFile,
		SkipRoutes:  *skipRoutes,
		Message:     *message,
		Preview:     *preview,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		return writeJSON(stdout, res)
	}

	action := "Deployed"
	if res.DryRun {
		action = "Dry-run OK"
	} else if *preview != "" {
		action = "Uploaded preview of"
	}
	fmt.Fprintf(stdout, "%s %s (%s) in %dms\n", action, res.WorkerName, res.Format, res.Timing.TotalMs)
	if res.AssetsOnly {
		fmt.Fprintf(stdout, "  worker:  assets-only\n")
	} else {
		fmt.Fprintf(stdout, "  bundle:  %s (%.2f KiB / gzip %.2f KiB) [%dms]\n",
			res.MainModule, float64(res.BundleBytes)/1024, float64(res.GzipBytes)/1024, res.Timing.BundleMs)
	}
	for _, db := range res.Migrations {
		fmt.Fprintf(stdout, "  d1:      %s: %s\n", db.Binding, strings.Join(db.Names, ", "))
	}
	if res.AssetsUpload != nil {
		fmt.Fprintf(stdout, "  assets:  %d uploaded, %d reused (%d total) [%dms]\n",
			res.AssetsUpload.UploadedFiles, res.AssetsUpload.ReusedFiles, res.AssetsUpload.TotalFiles, res.Timing.AssetsMs)
	} else if res.AssetsTotal > 0 {
		fmt.Fprintf(stdout, "  assets:  %d files scanned [%dms]\n", res.AssetsTotal, res.Timing.AssetsMs)
	}
	for _, u := range res.URLs {
		fmt.Fprintf(stdout, "  url:     %s\n", u)
	}
	if len(res.Crons) > 0 {
		fmt.Fprintf(stdout, "  crons:   %s\n", strings.Join(res.Crons, ", "))
	}
	for _, warn := range res.BundleWarns {
		fmt.Fprintf(stdout, "  warning: %s\n", warn)
	}
	return nil
}

// bundleConfig loads the Worker configuration in path, or treats path as the
// entrypoint itself when it is a file.
func bundleConfig(path string) (*config.WorkerConfig, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return config.Load(path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return &config.WorkerConfig{Dir: filepath.Dir(abs), Main: filepath.Base(abs)}, nil
}

func cmdBundle(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("bundle", flag.ContinueOnError)
	fs.SetOutput(stdout)
	outFile := fs.String("out", "", "write bundled main module to this file path")
	asJSON := fs.Bool("json", false, "output structured JSON")
	minify := fs.Bool("minify", false, "minify Worker bundle")
	sourcemap := fs.Bool("sourcemap", false, "emit source map")

	if err := parseFlagsReordered(fs, args); err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}

	start := time.Now()
	cfg, err := bundleConfig(dir)
	if err != nil {
		return err
	}
	if err := bundler.RunBuildCommand(ctx, cfg); err != nil {
		return err
	}
	res, err := bundler.Bundle(cfg, bundler.Options{Minify: *minify, SourceMap: *sourcemap})
	if err != nil {
		return err
	}
	elapsed := time.Since(start).Milliseconds()

	var written []string
	if *outFile != "" && !res.AssetsOnly {
		absOut, err := filepath.Abs(*outFile)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
			return err
		}
		for _, m := range res.Modules {
			target := filepath.Join(filepath.Dir(absOut), m.Name)
			if m.Name == res.MainModule {
				target = absOut
			}
			if err := os.WriteFile(target, m.Content, 0o644); err != nil {
				return err
			}
			written = append(written, target)
		}
	}

	if *asJSON {
		modSummaries := make([]map[string]any, 0, len(res.Modules))
		for _, m := range res.Modules {
			modSummaries = append(modSummaries, map[string]any{
				"name":         m.Name,
				"content_type": m.ContentType,
				"bytes":        len(m.Content),
			})
		}
		return writeJSON(stdout, map[string]any{
			"worker_name": resMainWorkerName(cfg),
			"assets_only": res.AssetsOnly,
			"main_module": res.MainModule,
			"total_bytes": res.TotalBytes,
			"gzip_bytes":  res.GzipBytes,
			"modules":     modSummaries,
			"written":     written,
			"warnings":    res.Warnings,
			"elapsed_ms":  elapsed,
		})
	}

	if res.AssetsOnly {
		fmt.Fprintf(stdout, "%s: assets-only worker (no script to bundle) [%dms]\n", cfg.Name, elapsed)
		return nil
	}
	fmt.Fprintf(stdout, "%s: %s (%.2f KiB / gzip %.2f KiB, %d module(s)) [%dms]\n",
		cfg.Name, res.MainModule, float64(res.TotalBytes)/1024, float64(res.GzipBytes)/1024, len(res.Modules), elapsed)
	for _, p := range written {
		fmt.Fprintf(stdout, "  wrote %s\n", p)
	}
	return nil
}

func resMainWorkerName(cfg *config.WorkerConfig) string { return cfg.Name }

func cmdInspect(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	fs.SetOutput(stdout)
	asJSON := fs.Bool("json", false, "output normalized WorkerConfig as JSON")

	if err := parseFlagsReordered(fs, args); err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(stdout, cfg)
	}

	fmt.Fprintf(stdout, "Worker: %s (%s)\n", cfg.Name, cfg.Format)
	fmt.Fprintf(stdout, "  config: %s\n", cfg.ConfigFile)
	if cfg.Main != "" {
		fmt.Fprintf(stdout, "  main:   %s\n", cfg.Main)
	} else {
		fmt.Fprintf(stdout, "  main:   (assets-only)\n")
	}
	if cfg.CompatibilityDate != "" {
		fmt.Fprintf(stdout, "  compat: %s", cfg.CompatibilityDate)
		if len(cfg.CompatibilityFlags) > 0 {
			fmt.Fprintf(stdout, " [%s]", strings.Join(cfg.CompatibilityFlags, ", "))
		}
		fmt.Fprintln(stdout)
	}
	if cfg.Assets != nil {
		fmt.Fprintf(stdout, "  assets: dir=%q binding=%q not_found=%q\n",
			cfg.Assets.Directory, cfg.Assets.Binding, cfg.Assets.NotFoundHandling)
	}
	if len(cfg.Domains) > 0 {
		fmt.Fprintf(stdout, "  domains: %s\n", strings.Join(cfg.Domains, ", "))
	}
	if len(cfg.Routes) > 0 {
		pats := make([]string, 0, len(cfg.Routes))
		for _, r := range cfg.Routes {
			pats = append(pats, r.Pattern)
		}
		fmt.Fprintf(stdout, "  routes:  %s\n", strings.Join(pats, ", "))
	}
	if len(cfg.Crons) > 0 {
		fmt.Fprintf(stdout, "  crons:   %s\n", strings.Join(cfg.Crons, ", "))
	}
	if len(cfg.Secrets) > 0 {
		fmt.Fprintf(stdout, "  secrets: %s\n", strings.Join(cfg.Secrets, ", "))
	}
	if len(cfg.Vars) > 0 {
		fmt.Fprintf(stdout, "  vars:    %d plain_text\n", len(cfg.Vars))
	}
	return nil
}

func cmdSecret(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: sky secret <list|put|delete> ...")
	}
	action := args[0]
	rest := args[1:]

	fs := flag.NewFlagSet("secret "+action, flag.ContinueOnError)
	fs.SetOutput(stdout)
	workerName := fs.String("name", "", "Worker script name (defaults to config in dir)")
	asJSON := fs.Bool("json", false, "output structured JSON")
	value := fs.String("value", "", "secret value (for put; reads stdin if omitted)")

	if err := parseFlagsReordered(fs, rest); err != nil {
		return err
	}

	resolveWorker := func(dirArg string) (string, string, error) {
		if *workerName != "" {
			return *workerName, "", nil
		}
		if dirArg == "" {
			dirArg = "."
		}
		cfg, err := config.Load(dirArg)
		if err != nil {
			return "", "", err
		}
		return cfg.Name, cfg.AccountID, nil
	}

	switch action {
	case "list":
		dir := "."
		if fs.NArg() > 0 {
			dir = fs.Arg(0)
		}
		name, acct, err := resolveWorker(dir)
		if err != nil {
			return err
		}
		client, err := cfapi.NewFromEnv(acct)
		if err != nil {
			return err
		}
		secrets, err := client.ListSecrets(ctx, name)
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(stdout, secrets)
		}
		if len(secrets) == 0 {
			fmt.Fprintf(stdout, "No secrets configured on %s\n", name)
			return nil
		}
		for _, s := range secrets {
			fmt.Fprintf(stdout, "%s\t%s\n", s.Name, s.Type)
		}
		return nil

	case "put":
		if fs.NArg() < 1 {
			return errors.New("usage: sky secret put <KEY> [dir] [--value val]")
		}
		key := fs.Arg(0)
		dir := "."
		if fs.NArg() > 1 {
			dir = fs.Arg(1)
		}
		name, acct, err := resolveWorker(dir)
		if err != nil {
			return err
		}
		secretVal := *value
		if secretVal == "" {
			raw, err := io.ReadAll(stdin)
			if err != nil {
				return fmt.Errorf("read secret value from stdin: %w", err)
			}
			secretVal = strings.TrimRight(string(raw), "\r\n")
		}
		if secretVal == "" {
			return fmt.Errorf("empty value for secret %q (pass --value or pipe on stdin)", key)
		}
		client, err := cfapi.NewFromEnv(acct)
		if err != nil {
			return err
		}
		if err := client.PutSecret(ctx, name, key, secretVal); err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(stdout, map[string]any{"worker": name, "secret": key, "status": "updated"})
		}
		fmt.Fprintf(stdout, "Updated secret %s on %s\n", key, name)
		return nil

	case "delete", "rm":
		if fs.NArg() < 1 {
			return errors.New("usage: sky secret delete <KEY> [dir]")
		}
		key := fs.Arg(0)
		dir := "."
		if fs.NArg() > 1 {
			dir = fs.Arg(1)
		}
		name, acct, err := resolveWorker(dir)
		if err != nil {
			return err
		}
		client, err := cfapi.NewFromEnv(acct)
		if err != nil {
			return err
		}
		if err := client.DeleteSecret(ctx, name, key); err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(stdout, map[string]any{"worker": name, "secret": key, "status": "deleted"})
		}
		fmt.Fprintf(stdout, "Deleted secret %s from %s\n", key, name)
		return nil

	default:
		return fmt.Errorf("unknown secret subcommand %q (expected list, put, or delete)", action)
	}
}

func cmdTurnstile(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: sky turnstile <get|ensure-domain> ...")
	}
	action := args[0]
	rest := args[1:]

	fs := flag.NewFlagSet("turnstile "+action, flag.ContinueOnError)
	fs.SetOutput(stdout)
	asJSON := fs.Bool("json", false, "output structured JSON")
	invisible := fs.Bool("invisible", true, "enforce invisible mode when ensuring domain")

	if err := parseFlagsReordered(fs, rest); err != nil {
		return err
	}

	client, err := cfapi.NewFromEnv("")
	if err != nil {
		return err
	}

	switch action {
	case "get":
		if fs.NArg() < 1 {
			return errors.New("usage: sky turnstile get <sitekey> [--json]")
		}
		widget, err := client.GetTurnstileWidget(ctx, fs.Arg(0))
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(stdout, widget)
		}
		fmt.Fprintf(stdout, "Sitekey: %s\nName:    %s\nMode:    %s\nDomains: %s\n",
			widget.Sitekey, widget.Name, widget.Mode, strings.Join(widget.Domains, ", "))
		return nil

	case "ensure-domain":
		if fs.NArg() < 2 {
			return errors.New("usage: sky turnstile ensure-domain <sitekey> <domain> [--invisible=true] [--json]")
		}
		widget, updated, err := client.EnsureTurnstileDomain(ctx, fs.Arg(0), fs.Arg(1), *invisible)
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(stdout, map[string]any{
				"updated": updated,
				"widget":  widget,
			})
		}
		status := "already authorized"
		if updated {
			status = "updated"
		}
		fmt.Fprintf(stdout, "Turnstile %s (%s): mode=%s domains=[%s]\n",
			widget.Sitekey, status, widget.Mode, strings.Join(widget.Domains, ", "))
		return nil

	default:
		return fmt.Errorf("unknown turnstile subcommand %q (expected get or ensure-domain)", action)
	}
}

func cmdDelete(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("delete", flag.ContinueOnError)
	fs.SetOutput(stdout)
	asJSON := fs.Bool("json", false, "output structured JSON")
	if err := parseFlagsReordered(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: sky delete <worker-name> [--json]")
	}
	name := fs.Arg(0)

	client, err := cfapi.NewFromEnv("")
	if err != nil {
		return err
	}
	if err := client.DeleteWorker(ctx, name); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(stdout, map[string]any{"worker": name, "status": "deleted"})
	}
	fmt.Fprintf(stdout, "Deleted worker %s\n", name)
	return nil
}

func cmdDoctor(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stdout)
	asJSON := fs.Bool("json", false, "output structured JSON")
	if err := parseFlagsReordered(fs, args); err != nil {
		return err
	}

	report := map[string]any{
		"version":    fullVersion(),
		"go_version": runtime.Version(),
		"platform":   runtime.GOOS + "/" + runtime.GOARCH,
	}

	var issues []string
	client, err := cfapi.NewFromEnv("")
	if err != nil {
		report["auth"] = "missing"
		issues = append(issues, err.Error())
	} else {
		if client.APIToken != "" {
			report["auth"] = "api_token"
			if verify, err := client.VerifyToken(ctx); err != nil {
				report["token_status"] = "invalid"
				issues = append(issues, fmt.Sprintf("token verification failed: %v", err))
			} else {
				report["token_status"] = verify.Status
			}
		} else {
			report["auth"] = "api_key"
		}

		if acctID, err := client.ResolveAccountID(ctx); err != nil {
			issues = append(issues, err.Error())
		} else {
			report["account_id"] = acctID
			if sub, err := client.GetAccountSubdomain(ctx); err == nil && sub != "" {
				report["workers_dev_subdomain"] = sub + ".workers.dev"
			}
		}
	}

	if cfg, err := config.Load("."); err == nil {
		report["cwd_config"] = map[string]any{
			"name":   cfg.Name,
			"format": cfg.Format,
			"file":   cfg.ConfigFile,
		}
	}

	report["ok"] = len(issues) == 0
	if len(issues) > 0 {
		report["issues"] = issues
	}

	if *asJSON {
		if err := writeJSON(stdout, report); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(stdout, "sky %s (%s %s/%s)\n", fullVersion(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
		fmt.Fprintf(stdout, "  auth:      %v", report["auth"])
		if ts, ok := report["token_status"]; ok {
			fmt.Fprintf(stdout, " (status: %v)", ts)
		}
		fmt.Fprintln(stdout)
		if acct, ok := report["account_id"]; ok {
			fmt.Fprintf(stdout, "  account:   %v\n", acct)
		}
		if sub, ok := report["workers_dev_subdomain"]; ok {
			fmt.Fprintf(stdout, "  subdomain: %v\n", sub)
		}
		if cwd, ok := report["cwd_config"].(map[string]any); ok {
			fmt.Fprintf(stdout, "  cwd:       %v (%v)\n", cwd["name"], cwd["format"])
		}
		for _, issue := range issues {
			fmt.Fprintf(stdout, "  ISSUE:     %s\n", issue)
		}
	}

	if len(issues) > 0 {
		return errors.New("doctor found configuration issues")
	}
	return nil
}
