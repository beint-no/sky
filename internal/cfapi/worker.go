package cfapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"

	"github.com/beint-no/sky/internal/assets"
	"github.com/beint-no/sky/internal/bundler"
	"github.com/beint-no/sky/pkg/config"
)

// UploadWorkerRequest holds everything required to PUT a Worker script (and/or
// static assets) to Cloudflare.
type UploadWorkerRequest struct {
	Config    *config.WorkerConfig
	Bundle    *bundler.Result
	Assets    *assets.Bundle
	AssetsJWT string
	Secrets   map[string]string // Optional secrets applied atomically as secret_text bindings
	Message   string            // Optional deployment message, such as a commit SHA
	Preview   string            // Upload an unpublished version under this preview alias
}

// WorkerUploadResult captures key fields returned by Cloudflare after uploading a Worker.
type WorkerUploadResult struct {
	ID           string `json:"id"`
	ETag         string `json:"etag"`
	ModifiedOn   string `json:"modified_on"`
	MigrationTag string `json:"migration_tag,omitempty"`
}

// UploadWorker uploads the bundled Worker script and metadata via
// PUT /accounts/{id}/workers/scripts/{name}.
func (c *Client) UploadWorker(ctx context.Context, req UploadWorkerRequest) (*WorkerUploadResult, error) {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return nil, err
	}
	cfg := req.Config

	var migrationsPayload map[string]any
	if len(cfg.Exports) == 0 && len(cfg.Migrations) > 0 && !req.Bundle.AssetsOnly && req.Preview == "" {
		migrationsPayload, err = c.resolveMigrationsPayload(ctx, accountID, cfg.Name, cfg.Migrations)
		if err != nil {
			return nil, fmt.Errorf("resolve Durable Object migrations: %w", err)
		}
	}

	metadata := BuildWorkerMetadata(req, migrationsPayload)
	metaJSON, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("marshal worker metadata: %w", err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	metaHeader := make(textproto.MIMEHeader)
	metaHeader.Set("Content-Disposition", `form-data; name="metadata"`)
	metaHeader.Set("Content-Type", "application/json")
	metaPart, err := mw.CreatePart(metaHeader)
	if err != nil {
		return nil, err
	}
	if _, err := metaPart.Write(metaJSON); err != nil {
		return nil, err
	}

	if !req.Bundle.AssetsOnly {
		for _, mod := range req.Bundle.Modules {
			mh := make(textproto.MIMEHeader)
			mh.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, mod.Name, mod.Name))
			mh.Set("Content-Type", mod.ContentType)
			part, err := mw.CreatePart(mh)
			if err != nil {
				return nil, err
			}
			if _, err := part.Write(mod.Content); err != nil {
				return nil, err
			}
		}
	}

	if err := mw.Close(); err != nil {
		return nil, err
	}

	// Strict inheritance fails the upload when a declared secret is missing on the Worker.
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s?excludeScript=true&bindings_inherit=strict",
		url.PathEscape(accountID), url.PathEscape(cfg.Name))
	method := http.MethodPut
	if req.Preview != "" {
		method = http.MethodPost
		apiPath = fmt.Sprintf("/accounts/%s/workers/scripts/%s/versions?bindings_inherit=strict",
			url.PathEscape(accountID), url.PathEscape(cfg.Name))
	}
	var res WorkerUploadResult
	if err := c.doRequest(ctx, method, apiPath, mw.FormDataContentType(), body.Bytes(), "", nil, &res); err != nil {
		if reqErr, ok := errors.AsType[*RequestError](err); ok && reqErr.HasCode(10057) {
			return nil, fmt.Errorf("upload worker %q: declared secrets must exist on the Worker (sky secret put) or come from --secrets-file: %w", cfg.Name, err)
		}
		return nil, fmt.Errorf("upload worker %q: %w", cfg.Name, err)
	}
	return &res, nil
}

// BuildWorkerMetadata constructs the exact Cloudflare Workers metadata JSON object
// matching Wrangler's createWorkerUploadForm format.
func BuildWorkerMetadata(req UploadWorkerRequest, migrations map[string]any) map[string]any {
	cfg := req.Config
	meta := make(map[string]any)
	annotations := make(map[string]string)
	if req.Message != "" {
		annotations["workers/message"] = req.Message
	}
	if req.Preview != "" {
		annotations["workers/alias"] = req.Preview
	}
	if len(annotations) > 0 {
		meta["annotations"] = annotations
	}

	var assetsPayload map[string]any
	if req.AssetsJWT != "" {
		assetCfg := make(map[string]any)
		if cfg.Assets != nil {
			if cfg.Assets.HTMLHandling != "" {
				assetCfg["html_handling"] = cfg.Assets.HTMLHandling
			}
			if cfg.Assets.NotFoundHandling != "" {
				assetCfg["not_found_handling"] = cfg.Assets.NotFoundHandling
			}
			if cfg.Assets.BasePath != "" {
				assetCfg["base_path"] = cfg.Assets.BasePath
			}
			if cfg.Assets.RunWorkerFirst != nil && (cfg.Assets.RunWorkerFirst.All != nil || cfg.Assets.RunWorkerFirst.Patterns != nil) {
				assetCfg["run_worker_first"] = cfg.Assets.RunWorkerFirst
			}
		}
		if req.Assets != nil {
			if req.Assets.Headers != "" {
				assetCfg["_headers"] = req.Assets.Headers
			}
			if req.Assets.Redirects != "" {
				assetCfg["_redirects"] = req.Assets.Redirects
			}
		}
		assetsPayload = map[string]any{
			"jwt":    req.AssetsJWT,
			"config": assetCfg,
		}
	}

	// Assets-only Worker (no user script).
	if req.Bundle == nil || req.Bundle.AssetsOnly {
		if assetsPayload != nil {
			meta["assets"] = assetsPayload
		}
		if cfg.CompatibilityDate != "" {
			meta["compatibility_date"] = cfg.CompatibilityDate
		}
		if len(cfg.CompatibilityFlags) > 0 {
			meta["compatibility_flags"] = cfg.CompatibilityFlags
		}
		if cfg.Observability != nil {
			meta["observability"] = cfg.Observability
		}
		return meta
	}

	meta["main_module"] = req.Bundle.MainModule
	if cfg.CompatibilityDate != "" {
		meta["compatibility_date"] = cfg.CompatibilityDate
	}
	if len(cfg.CompatibilityFlags) > 0 {
		meta["compatibility_flags"] = cfg.CompatibilityFlags
	}

	bindings := buildBindingsMetadata(cfg, req.Secrets)
	meta["bindings"] = bindings

	var keepBindings []string
	if cfg.KeepVars != nil && *cfg.KeepVars {
		keepBindings = append(keepBindings, "plain_text", "json")
	}
	meta["keep_bindings"] = append(keepBindings, "secret_text", "secret_key")

	if len(cfg.Exports) > 0 {
		meta["exports"] = cfg.Exports
	} else if len(migrations) > 0 {
		meta["migrations"] = migrations
	}

	if assetsPayload != nil {
		meta["assets"] = assetsPayload
	}
	if cfg.Observability != nil {
		meta["observability"] = cfg.Observability
	}
	if cfg.Placement != nil {
		meta["placement"] = cfg.Placement
	}
	if cfg.Limits != nil {
		meta["limits"] = cfg.Limits
	}

	return meta
}

func buildBindingsMetadata(cfg *config.WorkerConfig, secrets map[string]string) []map[string]any {
	bindings := make([]map[string]any, 0)

	// Plain text vars (sorted for deterministic output).
	if len(cfg.Vars) > 0 {
		keys := make([]string, 0, len(cfg.Vars))
		for k := range cfg.Vars {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			bindings = append(bindings, map[string]any{
				"name": k,
				"type": "plain_text",
				"text": cfg.Vars[k],
			})
		}
	}

	// JSON vars.
	if len(cfg.JSONVars) > 0 {
		keys := make([]string, 0, len(cfg.JSONVars))
		for k := range cfg.JSONVars {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			bindings = append(bindings, map[string]any{
				"name": k,
				"type": "json",
				"json": cfg.JSONVars[k],
			})
		}
	}

	// Inline secrets supplied at deploy time (e.g. --secrets-file).
	if len(secrets) > 0 {
		keys := make([]string, 0, len(secrets))
		for k := range secrets {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			bindings = append(bindings, map[string]any{
				"name": k,
				"type": "secret_text",
				"text": secrets[k],
			})
		}
	}

	// Declared secrets not supplied with this deploy must already exist on the Worker.
	for _, name := range cfg.Secrets {
		if _, supplied := secrets[name]; !supplied {
			bindings = append(bindings, map[string]any{"name": name, "type": "inherit"})
		}
	}

	// Static assets binding.
	if cfg.Assets != nil && cfg.Assets.Binding != "" {
		bindings = append(bindings, map[string]any{
			"name": cfg.Assets.Binding,
			"type": "assets",
		})
	}

	// Send Email bindings.
	for _, b := range cfg.SendEmail {
		entry := map[string]any{
			"name": b.Name,
			"type": "send_email",
		}
		if len(b.AllowedSenderAddresses) > 0 {
			entry["allowed_sender_addresses"] = b.AllowedSenderAddresses
		}
		if b.DestinationAddress != "" {
			entry["destination_address"] = b.DestinationAddress
		} else if len(b.AllowedDestinationAddresses) > 0 {
			entry["allowed_destination_addresses"] = b.AllowedDestinationAddresses
		}
		bindings = append(bindings, entry)
	}

	// Durable Objects.
	for _, b := range cfg.DurableObjects {
		entry := map[string]any{
			"name":       b.Name,
			"type":       "durable_object_namespace",
			"class_name": b.ClassName,
		}
		if b.ScriptName != "" && b.ScriptName != cfg.Name {
			entry["script_name"] = b.ScriptName
		}
		if b.Environment != "" {
			entry["environment"] = b.Environment
		}
		bindings = append(bindings, entry)
	}

	// D1 databases.
	for _, b := range cfg.D1Databases {
		entry := map[string]any{
			"name":        b.Binding,
			"type":        "d1",
			"database_id": b.DatabaseID,
		}
		bindings = append(bindings, entry)
	}

	// R2 buckets.
	for _, b := range cfg.R2Buckets {
		entry := map[string]any{
			"name":        b.Binding,
			"type":        "r2_bucket",
			"bucket_name": b.BucketName,
		}
		if b.Jurisdiction != "" {
			entry["jurisdiction"] = b.Jurisdiction
		}
		bindings = append(bindings, entry)
	}

	// KV namespaces.
	for _, b := range cfg.KVNamespaces {
		bindings = append(bindings, map[string]any{
			"name":         b.Binding,
			"type":         "kv_namespace",
			"namespace_id": b.ID,
		})
	}

	// Images.
	if cfg.Images != nil && cfg.Images.Binding != "" {
		bindings = append(bindings, map[string]any{
			"name": cfg.Images.Binding,
			"type": "images",
		})
	}

	// Rate limits.
	for _, b := range cfg.RateLimits {
		entry := map[string]any{
			"name":         b.Name,
			"type":         "ratelimit",
			"namespace_id": b.NamespaceID,
			"simple": map[string]int{
				"limit":  b.Simple.Limit,
				"period": b.Simple.Period,
			},
		}
		if b.Scope != "" {
			entry["scope"] = b.Scope
		}
		bindings = append(bindings, entry)
	}

	// Service bindings.
	for _, b := range cfg.Services {
		entry := map[string]any{
			"name":    b.Binding,
			"type":    "service",
			"service": b.Service,
		}
		if b.Environment != "" {
			entry["environment"] = b.Environment
		}
		if b.Entrypoint != "" {
			entry["entrypoint"] = b.Entrypoint
		}
		bindings = append(bindings, entry)
	}

	return bindings
}

// resolveMigrationsPayload mirrors Wrangler's getMigrationsToUpload: it checks
// the currently deployed script's migration_tag and skips already-applied steps.
func (c *Client) resolveMigrationsPayload(ctx context.Context, accountID, scriptName string, all []config.MigrationConfig) (map[string]any, error) {
	if len(all) == 0 {
		return nil, nil
	}
	var currentTag string
	var svc struct {
		DefaultEnvironment struct {
			Script *struct {
				MigrationTag string `json:"migration_tag"`
			} `json:"script"`
		} `json:"default_environment"`
	}
	svcPath := fmt.Sprintf("/accounts/%s/workers/services/%s",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	err := c.doJSON(ctx, http.MethodGet, svcPath, nil, &svc, nil)
	if err != nil {
		var reqErr *RequestError
		if !errors.As(err, &reqErr) || !reqErr.IsNotFound() {
			return nil, err
		}
	} else if svc.DefaultEnvironment.Script != nil {
		currentTag = svc.DefaultEnvironment.Script.MigrationTag
	}

	var toApply []config.MigrationConfig
	if currentTag == "" {
		toApply = all
	} else {
		foundIdx := -1
		for i, m := range all {
			if m.Tag == currentTag {
				foundIdx = i
				break
			}
		}
		if foundIdx == len(all)-1 {
			// Already up-to-date.
			return nil, nil
		}
		if foundIdx == -1 {
			toApply = all
		} else {
			toApply = all[foundIdx+1:]
		}
	}

	steps := make([]map[string]any, 0, len(toApply))
	for _, m := range toApply {
		step := make(map[string]any)
		if len(m.NewClasses) > 0 {
			step["new_classes"] = m.NewClasses
		}
		if len(m.NewSQLiteClasses) > 0 {
			step["new_sqlite_classes"] = m.NewSQLiteClasses
		}
		if len(m.RenamedClasses) > 0 {
			step["renamed_classes"] = m.RenamedClasses
		}
		if len(m.DeletedClasses) > 0 {
			step["deleted_classes"] = m.DeletedClasses
		}
		if len(m.TransferredClasses) > 0 {
			step["transferred_classes"] = m.TransferredClasses
		}
		steps = append(steps, step)
	}

	payload := map[string]any{
		"new_tag": all[len(all)-1].Tag,
		"steps":   steps,
	}
	if currentTag != "" {
		payload["old_tag"] = currentTag
	}
	return payload, nil
}

// DeleteWorker deletes a Worker script from the account.
func (c *Client) DeleteWorker(ctx context.Context, scriptName string) error {
	accountID, err := c.ResolveAccountID(ctx)
	if err != nil {
		return err
	}
	apiPath := fmt.Sprintf("/accounts/%s/workers/scripts/%s?force=true",
		url.PathEscape(accountID), url.PathEscape(scriptName))
	if err := c.doJSON(ctx, http.MethodDelete, apiPath, nil, nil, nil); err != nil {
		return fmt.Errorf("delete worker %q: %w", scriptName, err)
	}
	return nil
}
