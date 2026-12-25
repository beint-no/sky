# sky

Deploys Cloudflare Workers. Keep `README.md` in sync with behavior.

- Deploy only; [lyn](https://github.com/beint-no/lyn) and [reai-site](https://github.com/beint-no/reai-site) read Worker config via `pkg/config` (its types and `Load` are public API).
- Track the current Go toolchain (`go 1.28rc1` until `1.28.0` ships): bump `go.mod`, run `go get -u ./... && go mod tidy`. Use `encoding/json/v2` only (case-sensitive—tag every field; use `omitzero` for scalars/pointers since `omitempty` keeps `false`/`0`).
- One way per task: no extra flags, aliases, formats, or fallbacks.
- Unsupported settings and unreadable API responses must error, never be ignored.
- Order dependent steps (`assets → D1 migrations → Worker upload → settings`); run everything else concurrently.
- Require `gofmt`, `go vet ./...`, and `go test -race ./...`. Before releasing, verify `inspect --json` and `deploy --dry-run --json` on real Workers and test-deploy a throwaway Worker (tests use a fake API).
- Release: set `Version` in `internal/cli/cli.go`, merge, push `v*`, then bump version + SHA-256 in `reai` (`storefront-deploy.yml`), `reai-site` (`build-storefront.yml`, `reai/lint/go.mod`), `reai-apps`, `ecomtools`, and `lyn` (`go.mod`).
