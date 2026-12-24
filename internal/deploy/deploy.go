package deploy

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/beint-no/sky/internal/assets"
	"github.com/beint-no/sky/internal/bundler"
	"github.com/beint-no/sky/internal/cfapi"
	"github.com/beint-no/sky/internal/parallel"
	"github.com/beint-no/sky/pkg/config"
)

// Options controls a `sky deploy` run.
type Options struct {
	Dir         string
	DryRun      bool
	SkipRoutes  bool // Leave custom domains and zone routes as they are.
	Message     string
	Preview     string // Upload an unpublished version with its own URL instead of deploying.
	Minify      bool
	SourceMap   bool
	SecretsFile string
	Client      *cfapi.Client // Optional injected client (tests); built from env if nil.
}

var previewAlias = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)

// Timing reports wall-clock durations for each deployment phase.
type Timing struct {
	ConfigMs int64 `json:"config_ms"`
	BundleMs int64 `json:"bundle_ms"`
	AssetsMs int64 `json:"assets_ms"`
	UploadMs int64 `json:"upload_ms"`
	RoutesMs int64 `json:"routes_ms"`
	TotalMs  int64 `json:"total_ms"`
}

// Result summarizes the outcome of a deploy (or dry-run).
type Result struct {
	WorkerName   string                   `json:"worker_name"`
	Format       config.Format            `json:"format"`
	DryRun       bool                     `json:"dry_run"`
	AssetsOnly   bool                     `json:"assets_only"`
	MainModule   string                   `json:"main_module,omitempty"`
	BundleBytes  int                      `json:"bundle_bytes,omitzero"`
	GzipBytes    int                      `json:"gzip_bytes,omitzero"`
	BundleWarns  []string                 `json:"bundle_warnings,omitempty"`
	AssetsTotal  int                      `json:"assets_total,omitzero"`
	AssetsUpload *cfapi.AssetUploadResult `json:"assets_upload,omitzero"`
	WorkerETag   string                   `json:"worker_etag,omitempty"`
	URLs         []string                 `json:"urls,omitempty"`
	Crons        []string                 `json:"crons,omitempty"`
	Migrations   []DatabaseMigrations     `json:"d1_migrations,omitempty"`
	Metadata     map[string]any           `json:"metadata,omitempty"`
	Timing       Timing                   `json:"timing"`
}

// DatabaseMigrations lists the migrations applied to one D1 database, or on a
// dry-run every migration found on disk.
type DatabaseMigrations struct {
	Binding string   `json:"binding"`
	Names   []string `json:"names"`
}

// Run deploys the Worker in opts.Dir. Bundling and asset hashing run together,
// then assets, D1 migrations and the Worker upload in order, since each needs the
// one before it, and finally the settings that live outside the uploaded version.
func Run(ctx context.Context, opts Options) (*Result, error) {
	totalStart := time.Now()
	res := &Result{DryRun: opts.DryRun}

	// 1. Load config (pure Go, zero Node).
	t0 := time.Now()
	cfg, err := config.Load(opts.Dir)
	if err != nil {
		return nil, err
	}
	res.Timing.ConfigMs = time.Since(t0).Milliseconds()
	res.WorkerName = cfg.Name
	res.Format = cfg.Format

	// Load optional secrets file.
	var secrets map[string]string
	if opts.SecretsFile != "" {
		raw, err := os.ReadFile(opts.SecretsFile)
		if err != nil {
			return nil, fmt.Errorf("read secrets file %q: %w", opts.SecretsFile, err)
		}
		if err := json.Unmarshal(raw, &secrets); err != nil {
			return nil, fmt.Errorf("parse secrets file %q as JSON object of string values: %w", opts.SecretsFile, err)
		}
	}

	if opts.Preview != "" && (!previewAlias.MatchString(opts.Preview) || len(opts.Preview)+1+len(cfg.Name) > 63) {
		return nil, fmt.Errorf("preview %q must be lowercase letters, digits and dashes, start with a letter and fit in 63 characters with the Worker name", opts.Preview)
	}
	if err := bundler.RunBuildCommand(ctx, cfg); err != nil {
		return nil, err
	}

	// 2. Bundle the script and hash the static assets.
	var bundleRes *bundler.Result
	var assetBundle *assets.Bundle
	if err := parallel.Do(func() (err error) {
		start := time.Now()
		bundleRes, err = bundler.Bundle(cfg, bundler.Options{Minify: opts.Minify, SourceMap: opts.SourceMap})
		res.Timing.BundleMs = time.Since(start).Milliseconds()
		return err
	}, func() (err error) {
		if !cfg.HasAssets() {
			return nil
		}
		start := time.Now()
		assetBundle, err = assets.Scan(cfg.AssetsDirAbs())
		res.Timing.AssetsMs = time.Since(start).Milliseconds()
		return err
	}); err != nil {
		return nil, err
	}
	res.AssetsOnly = bundleRes.AssetsOnly
	res.MainModule = bundleRes.MainModule
	res.BundleBytes = bundleRes.TotalBytes
	res.GzipBytes = bundleRes.GzipBytes
	res.BundleWarns = bundleRes.Warnings
	if assetBundle != nil {
		res.AssetsTotal = len(assetBundle.Files)
	}

	migrations := make(map[string][]cfapi.D1Migration)
	for _, db := range cfg.D1Databases {
		if db.MigrationsDir == "" {
			continue
		}
		dir := db.MigrationsDir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cfg.Dir, dir)
		}
		if migrations[db.Binding], err = cfapi.LoadD1Migrations(dir); err != nil {
			return nil, err
		}
	}

	// Dry-run stops before touching Cloudflare's API.
	if opts.DryRun {
		for _, db := range cfg.D1Databases {
			var names []string
			for _, m := range migrations[db.Binding] {
				names = append(names, m.Name)
			}
			if len(names) > 0 {
				res.Migrations = append(res.Migrations, DatabaseMigrations{Binding: db.Binding, Names: names})
			}
		}
		dryJWT := ""
		if assetBundle != nil {
			dryJWT = "<dry-run-assets-jwt>"
		}
		res.Metadata = cfapi.BuildWorkerMetadata(cfapi.UploadWorkerRequest{
			Config:    cfg,
			Bundle:    bundleRes,
			Assets:    assetBundle,
			AssetsJWT: dryJWT,
			Secrets:   secrets,
			Message:   opts.Message,
		}, nil)
		for _, d := range cfg.Domains {
			res.URLs = append(res.URLs, "https://"+d)
		}
		for _, r := range cfg.Routes {
			res.URLs = append(res.URLs, r.Pattern)
		}
		res.Crons = cfg.Crons
		res.Timing.TotalMs = time.Since(totalStart).Milliseconds()
		return res, nil
	}

	// 3. Create Cloudflare API client.
	client := opts.Client
	if client == nil {
		client, err = cfapi.NewFromEnv(cfg.AccountID)
		if err != nil {
			return nil, err
		}
	}

	// 4. Upload static assets by content hash, and look up the workers.dev name for the URL.
	workersDev := len(cfg.Domains) == 0 && len(cfg.Routes) == 0
	if cfg.WorkersDev != nil {
		workersDev = *cfg.WorkersDev
	}
	var assetsJWT, subdomain string
	if err := parallel.Do(func() error {
		if assetBundle == nil {
			return nil
		}
		start := time.Now()
		uploaded, err := client.UploadAssets(ctx, cfg.Name, assetBundle)
		if err != nil {
			return err
		}
		assetsJWT, res.AssetsUpload = uploaded.JWT, uploaded
		res.Timing.AssetsMs += time.Since(start).Milliseconds()
		return nil
	}, func() (err error) {
		if opts.Preview == "" && !workersDev {
			return nil
		}
		subdomain, err = client.GetAccountSubdomain(ctx)
		return err
	}); err != nil {
		return nil, err
	}

	// 5. Bring D1 schemas up to date before the code that needs them goes live.
	for _, db := range cfg.D1Databases {
		if opts.Preview != "" {
			break // A preview shares the live database, which must keep the live schema.
		}
		applied, err := client.ApplyD1Migrations(ctx, db.DatabaseID, db.MigrationsTable, migrations[db.Binding])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", db.Binding, err)
		}
		if len(applied) > 0 {
			res.Migrations = append(res.Migrations, DatabaseMigrations{Binding: db.Binding, Names: applied})
		}
	}

	// 6. Upload Worker script + metadata.
	t0 = time.Now()
	workerRes, err := client.UploadWorker(ctx, cfapi.UploadWorkerRequest{
		Config:    cfg,
		Bundle:    bundleRes,
		Assets:    assetBundle,
		AssetsJWT: assetsJWT,
		Secrets:   secrets,
		Message:   opts.Message,
		Preview:   opts.Preview,
	})
	if err != nil {
		return nil, err
	}
	res.WorkerETag = workerRes.ETag
	res.Timing.UploadMs = time.Since(t0).Milliseconds()

	if opts.Preview != "" {
		res.URLs = []string{fmt.Sprintf("https://%s-%s.%s.workers.dev", opts.Preview, cfg.Name, subdomain)}
		res.Timing.TotalMs = time.Since(totalStart).Milliseconds()
		return res, nil
	}

	// 7. Sync workers.dev, custom domains, zone routes and schedules.
	t0 = time.Now()
	var routes []string
	if err := parallel.Do(func() error {
		_, err := client.SetSubdomain(ctx, cfg.Name, workersDev, cfg.PreviewURLs)
		return err
	}, func() error {
		if len(cfg.Domains) == 0 || opts.SkipRoutes {
			return nil
		}
		return client.SyncCustomDomains(ctx, cfg.Name, cfg.Domains)
	}, func() (err error) {
		if len(cfg.Routes) == 0 || opts.SkipRoutes {
			return nil
		}
		routes, err = client.SyncRoutes(ctx, cfg.Name, cfg.Routes)
		return err
	}, func() error {
		if cfg.Crons == nil {
			return nil
		}
		return client.SyncCrons(ctx, cfg.Name, cfg.Crons)
	}); err != nil {
		return nil, fmt.Errorf("the new version is live, but its settings are not complete: %w", err)
	}
	if workersDev {
		res.URLs = append(res.URLs, fmt.Sprintf("https://%s.%s.workers.dev", cfg.Name, subdomain))
	}
	if !opts.SkipRoutes {
		for _, d := range cfg.Domains {
			res.URLs = append(res.URLs, "https://"+d)
		}
	}
	res.URLs = append(res.URLs, routes...)
	res.Crons = cfg.Crons

	res.Timing.RoutesMs = time.Since(t0).Milliseconds()
	res.Timing.TotalMs = time.Since(totalStart).Milliseconds()
	return res, nil
}
