# sky

Fast, zero-Node native Cloudflare Workers deployer, bundler, and config engine in Go.

Replaces `wrangler`, `cf`, `workerd`, `miniflare`, `npm ci`, and hundreds of megabytes of `node_modules` with a single static Go binary.

## Features

- **Pure-Go Config Engine (`github.com/beint-no/sky/pkg/config`)**: Zero Node.js required. Auto-detects and parses:
  - `sky.toml` (clean declarative native format)
  - `cloudflare.config.ts` (+ companion `wrangler.config.ts`), including `defineConfig(({ mode }) => ...)` conditional spreads, `bindings.*`, `exports.*`, and `triggers.*`
  - `wrangler.jsonc` / `wrangler.json` (stateful comment & trailing-comma stripper that preserves URLs in strings)
  - `wrangler.toml`
- **Embedded Native Go Bundler**: Embeds `esbuild/pkg/api` directly inside the binary (zero subprocesses, zero Node). Supports ESM Workers, TypeScript, JSON/text/HTML/SQL/WASM imports, and assets-only Workers.
- **Direct Cloudflare REST API v4 Client**:
  - Content-hashed 3-step Workers Static Assets upload (BLAKE3 manifest hashing matching Wrangler 100%, `.assetsignore`, `_headers`, `_redirects`, concurrent bucket uploads, and deduplication).
  - Multipart ES-module Worker upload with full binding metadata (`plain_text`, `json`, `secret_text`, `assets`, `send_email`, `durable_object_namespace`, `d1`, `r2_bucket`, `kv_namespace`, `images`, `ratelimit`, `service`), `keep_bindings` (never wipes existing secrets), Durable Object `exports` and incremental `migrations`, `observability`, `placement`, and `limits`.
  - Post-deploy sync for `workers.dev` / `preview_urls`, Custom Domains, Zone Routes, and Cron Triggers.
  - Worker Secrets (`list`, `put`, `delete`) and Turnstile widget inspection/domain authorization (`get`, `ensure-domain`).

## Install

```sh
make install
```

Or download a prebuilt binary from [GitHub Releases](https://github.com/beint-no/sky/releases).

## Usage

```sh
sky deploy [dir] [--dry-run] [--json] [--mode ci] [--env name] [--secrets-file path]
sky bundle [dir] [--out file] [--json] [--mode ci] [--minify]
sky inspect [dir] [--json] [--mode ci] [--env name]
sky secret list|put|delete [dir] [--name worker]
sky turnstile get <sitekey> [--json]
sky turnstile ensure-domain <sitekey> <domain> [--invisible=true] [--json]
sky delete <worker-name>
sky doctor [--json]
sky version
```

### Credentials

Set `CLOUDFLARE_API_TOKEN` and (optionally) `CLOUDFLARE_ACCOUNT_ID` (auto-discovered if the token has access to a single account).

## Go Library Usage

Other Go tools (such as `lyn`) can parse any Cloudflare Worker config directly without Node.js:

```go
cfg, err := config.Load(dir, config.LoadOptions{})
```
