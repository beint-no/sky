# sky

Deploys Cloudflare Workers from a single static Go binary—no Node, Wrangler, or `node_modules`.

- Bundles ES modules and TypeScript via embedded esbuild (text/HTML/SQL inlined; `.wasm`/`.bin` uploaded as separate modules).
- Uploads static assets by content hash (changed files only), supporting `_headers`, `_redirects`, and `.assetsignore`.
- Publishes code, bindings, Durable Object classes, and assets atomically; keeps existing secrets and fails if any `secrets.required` entry is missing.
- Runs pending D1 migrations before cutover when `migrations_dir` is set (Wrangler-compatible tracking; rolls back and aborts on failure).
- Reconciles `domains` (Custom Domains) and `triggers.crons` declaratively (empty list clears); zone routes are additive only.

## Install

```sh
go install github.com/beint-no/sky/cmd/sky@latest
```

Prebuilt macOS/Linux binaries and checksums: [releases](https://github.com/beint-no/sky/releases).

## Usage

Set `CLOUDFLARE_API_TOKEN` (and `CLOUDFLARE_ACCOUNT_ID` if the token accesses multiple accounts).

```sh
sky deploy [dir] [--dry-run] [--json] [--preview alias] [--message text] [--secrets-file path] [--skip-routes] [--minify] [--sourcemap]
sky bundle [dir | entrypoint] [--out file] [--json] [--minify] [--sourcemap]
sky inspect [dir] [--json]
sky secret list [dir] [--name worker] [--json]
sky secret put|delete <KEY> [dir] [--name worker]
sky turnstile get <sitekey> [--json]
sky turnstile ensure-domain <sitekey> <domain> [--invisible=true] [--json]
sky delete <worker-name> [--json]
sky doctor [--json]
sky version
```

- `--preview pr-12`: uploads an unpublished preview at `https://pr-12-<worker>.<account>.workers.dev` using live secrets/bindings without changing the live version, domains, crons, or D1 schemas (Worker must already exist with preview URLs enabled). Cloudflare blocks `secret put` while an unpublished preview is newest—deploy live first.
- `secret put`: reads the secret from stdin only (keeps it out of shell history).
- `--skip-routes`: skips Custom Domains and zone routes (for tokens without zone permissions).

## Configuration

Reads `sky.toml`, falling back to `wrangler.jsonc`. Uses [Wrangler's keys](https://developers.cloudflare.com/workers/wrangler/configuration/) plus `domains` for Custom Domains. Unsupported keys are errors.

```toml
name = "example"
main = "worker.js"
compatibility_date = "2026-12-16"
workers_dev = false
preview_urls = false
domains = ["example.com"]
secrets.required = ["API_KEY"]

[assets]
directory = "./public"
binding = "ASSETS"
not_found_handling = "404-page"
run_worker_first = ["/api/*"]

[[durable_objects.bindings]]
name = "STATE"
class_name = "State"

[exports.State]
type = "durable-object"
storage = "sqlite"
```

No local runtime—run locally with `wrangler dev -c sky.toml`.

Go callers can load the same config via `config.Load(dir)` in `github.com/beint-no/sky/pkg/config`.
