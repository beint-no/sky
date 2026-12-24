# sky

Deploys any Cloudflare Worker from one static Go binary, without Node, Wrangler or `node_modules`.

- Bundles ES modules and TypeScript with embedded esbuild. Text, HTML and SQL imports are inlined; `.wasm` and `.bin` upload as separate modules.
- Uploads static assets by content hash, so only changed files are sent. Supports `_headers`, `_redirects` and `.assetsignore`.
- Uploads code, bindings, Durable Object classes and assets as one version. Existing secrets are kept, and a deploy fails if a secret in `secrets.required` is missing.
- Applies pending D1 migrations before the new code goes live when a database sets `migrations_dir`. It keeps the same record as Wrangler, and a migration that fails is rolled back and stops the deploy.
- Makes `domains` the Worker's complete set of Custom Domains and `triggers.crons` its complete set of schedules (an empty list clears them). Zone routes are only added.

## Install

```sh
go install github.com/beint-no/sky/cmd/sky@latest
```

Prebuilt macOS and Linux binaries with checksums are on the [releases page](https://github.com/beint-no/sky/releases).

## Usage

Set `CLOUDFLARE_API_TOKEN`, and `CLOUDFLARE_ACCOUNT_ID` if the token can reach more than one account.

```sh
sky deploy [dir] [--dry-run] [--json] [--preview alias] [--message text] [--secrets-file path] [--skip-routes] [--minify] [--sourcemap]
sky bundle [dir | entrypoint] [--out file] [--json] [--minify] [--sourcemap]
sky inspect [dir] [--json]
sky secret list|put|delete [KEY] [dir] [--name worker]
sky turnstile get <sitekey> [--json]
sky turnstile ensure-domain <sitekey> <domain> [--invisible=true] [--json]
sky delete <worker-name>
sky doctor [--json]
```

`--preview pr-12` uploads an unpublished version of the same Worker at `https://pr-12-<worker>.<account>.workers.dev`. It uses the live secrets and bindings, and leaves the live version, domains, schedules and database schemas alone. The Worker must already exist and allow preview URLs. Cloudflare refuses `secret put` while the newest version is an unpublished preview; deploy the live version again first.

`secret put` reads the value from stdin only, so it stays out of the shell history. `--skip-routes` leaves custom domains and zone routes alone, for tokens without zone access.

## Configuration

sky reads `sky.toml`, or `wrangler.jsonc` if there is none. Both use [Wrangler's keys](https://developers.cloudflare.com/workers/wrangler/configuration/), plus `domains` as a shorthand for Custom Domains. A setting sky does not support is an error, never ignored.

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

sky has no local runtime. To run a Worker locally, use `npx wrangler dev -c sky.toml`.

Go programs can read the same configuration with `config.Load(dir)` from `github.com/beint-no/sky/pkg/config`.
