# sky

Deploys Cloudflare Workers. README.md is the user reference; keep it in sync with behaviour.

- sky only deploys. [lyn](https://github.com/beint-no/lyn) builds the static sites, and
  [reai-site](https://github.com/beint-no/reai-site) holds what customer sites need. Both read
  Worker configuration through `pkg/config`, so its types and `Load` are a public API.
- Current Go toolchain only (`go.mod` currently tracks `go 1.28rc1` until `1.28.0` ships): set it
  in `go.mod`, run `go get -u ./...` and `go mod tidy`. Use
  `encoding/json/v2`, never `encoding/json`. It matches names case-sensitively, so tag every field,
  and `omitempty` does not drop false or 0, so use `omitzero` for scalars and pointers.
- One way to do each thing. Do not add flags, aliases, formats or fallbacks.
- An unsupported setting or an unreadable API response is an error, never ignored.
- Order matters where a step needs the one before it: assets, D1 migrations, Worker upload, settings.
  Run everything else at the same time.
- `gofmt`, `go vet ./...` and `go test -race ./...` must pass. Before a release, check that
  `inspect --json` and `deploy --dry-run --json` are unchanged for real Workers, and deploy a
  throwaway Worker, since the tests use a fake API.
- Release by setting `Version` in `internal/cli/cli.go`, merging, and pushing the matching `v*` tag.
  Then update the version and checksum where sky is pinned: reai (`storefront-deploy.yml`),
  reai-site (`build-storefront.yml`, `reai/lint/go.mod`), reai-apps, ecomtools and lyn (`go.mod`).
