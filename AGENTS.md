# Agent guide

Guide for engineers and AI coding tools working in this repository. Start with [README.md](README.md) for what the product is and [docs/design.md](docs/design.md) for how it is built.

## Repo Classification

- **Archetype:** `go:service`.
- **Capabilities:** HTTP API with OpenAPI contract, Postgres storage with embedded migrations, background jobs with leader election, CLI, Prometheus metrics, Helm chart and Compose file, container image.
- **Also in this repo:** four client SDKs (Go, Python, TypeScript, Java), browser web components, a static staff console, and notice and message content. They share one conformance fixture with the server, which is why they live here ([ADR 0010](docs/adr/0010-stack-and-dependencies.md) records the dependency stance).

## Layout

The repository root holds six directories. Each has one job.

| Path | What it holds |
| --- | --- |
| `backend/` | The server: one Go module (`github.com/lattiq/consent/backend`) |
| `frontend/` | Browser code: the embeddable web components and the staff console |
| `api/` | The HTTP contract (`openapi.yaml`) and the Bruno collection that exercises it |
| `sdk/` | Client SDKs in Go, Python, TypeScript and Java, and their shared fixture |
| `deploy/` | Compose file, Helm chart, Prometheus rules |
| `docs/` | Design, ADRs, security, compliance mapping, guides, channel and checklist pages |

Inside `backend/`:

| Path | What it holds |
| --- | --- |
| `cmd/consent/` | The binary: `serve`, `migrate`, `config`, `evidence`, `checks`, `keys`, `healthcheck`, `version` |
| `internal/` | Server packages, by layer ([ADR 0012](docs/adr/0012-package-layout.md)): `api`, `engine`, `store` and `store/postgres`, `consent` (domain), `config`, `notice`, `jcs`, `sign`, `evidence`, `auth`, `jobs`, `obs` (logs, traces and metrics) |
| `content/` | Notice and message templates per language, and the checker |
| `defaults/` | DPDP defaults loaded by the config |
| `schema/` | JSON Schema for the config file |
| `openapi/` | The copy of `api/openapi.yaml` and the API reference page the server embeds for `/openapi.yaml` and `/docs` |
| `examples/lending/` | A complete example config, used by tests and the quickstart |
| `bench/` | Load benchmark |
| `tools/devidp/` | A development-only OIDC provider |
| `tools/fixturegen/` | Regenerates the SDK fixture in `sdk/testdata/` |

Inside `frontend/`:

| Path | What it holds |
| --- | --- |
| `web/` | Shadow-DOM custom elements. Vanilla ES modules, no build step, no dependencies. |
| `console/` | Staff console. Vanilla ES modules, no build step. |

## Build and test

A Makefile wraps the commands. Run `make help` for the list.

| Target | Does |
| --- | --- |
| `make help` | List targets |
| `make install` | Install the pinned dev tools (golangci-lint, goimports, delve) |
| `make build` | Build `bin/consent` |
| `make dev` | Run the server from source |
| `make test` | `go vet` and Go tests with the race detector. They start an embedded Postgres 16. |
| `make lint` | golangci-lint |
| `make check` | Lint and test. Run it before every commit. |
| `make api-test` | Run the Bruno collection in `api/bruno/` against a running server. Secrets come from `api/bruno/.env` (see `.env.example`). |
| `make quickstart` | Start Postgres and a server with the lending example in Docker, with the API reference at http://127.0.0.1:8080/docs and a demo key. `make quickstart-down` removes it. |
| `make fix` | Format, apply lint fixes, tidy modules |
| `make version` | Show the version and commit |

Run `make` from the repository root. Go targets run in `backend/` (through `go -C backend`) and frontend targets in `frontend/`. To work on one part directly, `cd` into it: `backend/` is a plain Go module and `frontend/` a plain npm package.

SDK, frontend and content checks have their own targets in the Makefile and their own commands in each README.

## Conventions

- Go: standard library first. A new runtime dependency needs a line in [design §20](docs/design.md#20-dependency-budget) saying why the standard library cannot do the job.
- Errors are wrapped with `%w` and say what failed. API errors are `application/problem+json`.
- Logging is `log/slog`. Use the `*Context` calls so the request and trace ids are added, and name messages `component.Method verb`, for example `jobs.Runner job errored`. Never log a principal id at info level, a key, a token or a request body.
- Evidence rules are frozen: canonicalisation, normalisation and hashing do not change without a new ADR. Tests with fixed vectors guard them.
- Interfaces are declared by the consumer and take only the methods it uses.
- A new or changed API operation updates `api/openapi.yaml` (then `go -C backend generate ./openapi` refreshes the copy the server embeds), gets a request with a status test in `api/bruno/`, and updates the SDKs that call it.
- Every behaviour change has a test. Every flag is documented in [docs/guides/operate.md](docs/guides/operate.md) or [docs/guides/config.md](docs/guides/config.md).
- Docs: plain words, short sentences, no em dashes. Each page opens with an Audience line and a Scope line.
- Commits: small and logical, one concern each. Do not commit generated files or secrets.

## Recorded exceptions

Places where this repo departs from common Go service practice, with the reason.

| Exception | Decision |
| --- | --- |
| Dev tool directives live in `backend/tools/tools.mod`, not `backend/go.mod`, so the server module graph and the Docker build stay lean. The file is not named `go.mod` so `backend/tools/devidp` stays in the server module. | `make install` |
| Standard-library router, no web framework | [ADR 0010](docs/adr/0010-stack-and-dependencies.md) |
| pgx and hand-written SQL, no ORM; own forward-only migrator | [ADR 0010](docs/adr/0010-stack-and-dependencies.md) |
| Stdlib `flag` CLI, no Cobra or viper | [ADR 0010](docs/adr/0010-stack-and-dependencies.md) |
| Prometheus pull on a private admin port; tracing opt-in | [ADR 0010](docs/adr/0010-stack-and-dependencies.md) |
| RFC 9457 problem+json error bodies | [ADR 0010](docs/adr/0010-stack-and-dependencies.md) |
| `backend/openapi/openapi.yaml` is a committed copy of `api/openapi.yaml`, because the Docker build sees only `backend/`. A test fails while they differ; `go -C backend generate ./openapi` refreshes it. | `backend/openapi/openapi.go` |
| Package layout by layer, not by domain | [ADR 0012](docs/adr/0012-package-layout.md) |
| Bearer API keys for systems, direct OIDC for staff | [ADR 0008](docs/adr/0008-authentication.md) |
| One binary, distroless image, Helm and Compose, signed releases | [ADR 0009](docs/adr/0009-packaging.md) |
| Principal ids are opaque pseudonyms the server does not hash | [ADR 0011](docs/adr/0011-opaque-principal-ids.md) |
| Vanilla JS for `frontend/web/` and `frontend/console/`, no framework or build | Browser code is embedded in third-party pages and must have no dependencies |
| Server and four SDKs in one repository | One shared conformance fixture keeps them in step |
| Per-principal state is derived at read time; events are insert-only | [ADR 0001](docs/adr/0001-lazy-state.md), [ADR 0003](docs/adr/0003-evidence-chain-and-signing.md) |
