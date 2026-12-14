# Contributing

**Audience:** anyone who wants to report a problem, suggest a change or send a pull request.
**Scope:** how to set up, what a change must include, and how review works. How the system works is in [docs/design.md](docs/design.md).

Thank you for helping. Taking part means following the [Code of Conduct](CODE_OF_CONDUCT.md).

## Before you start

- **Bugs and small fixes:** open an issue or send a pull request straight away.
- **New features, API changes or schema changes:** open an issue first and describe the problem. The API, the database schema and the evidence format are hard to change once people depend on them, so these need agreement before code.
- **Security problems:** do not open an issue. Follow [SECURITY.md](SECURITY.md).

## Set up

You need:

| Tool | Version | For |
| --- | --- | --- |
| Go | 1.26 (see `backend/go.mod`) | the server, CLI and Go SDK |
| Node.js | 22.18 or later (`frontend/.nvmrc`) | frontend linting and tests, TypeScript SDK |
| Python | 3.11 or later, with [uv](https://docs.astral.sh/uv/) | content checks, Python SDK |
| Java | 17 | Java SDK |
| Docker | any recent | optional: the image, Compose, a local Postgres |

The Go tests start their own Postgres 16, so you do not need one to run them.

```
make install          # pinned Go dev tools: golangci-lint, goimports, delve
make frontend-install # frontend lint and type-check tools
make help             # every target
```

The [README](README.md) quickstart runs the whole system locally in about 15 minutes.

## Where things live

| Directory | What it holds |
| --- | --- |
| `backend/` | The Go server, CLI, notice content and example config |
| `frontend/` | The embeddable web components and the staff console |
| `api/` | The OpenAPI contract and the Bruno collection |
| `sdk/` | Go, Python, TypeScript and Java clients |
| `deploy/` | Compose file, Helm chart, Prometheus rules |
| `docs/` | Design, decisions (ADRs), guides |

[AGENTS.md](AGENTS.md) has the full layout and the coding conventions.

## What a change must include

- **Tests.** Every behaviour change has a test. Bug fixes start with a test that fails without the fix.
- **Docs.** Every flag is documented in [docs/guides/operate.md](docs/guides/operate.md) or [docs/guides/config.md](docs/guides/config.md). Docs use plain words and short sentences, and each page opens with an Audience line and a Scope line.
- **API changes move together.** A change to the HTTP API updates `api/openapi.yaml`, the Bruno collection in `api/bruno/`, and each SDK that calls the endpoint. The contract test fails if the server and `api/openapi.yaml` disagree.
- **Evidence rules stay fixed.** Canonicalisation, normalisation and hashing do not change without a new ADR in [docs/adr](docs/adr). Tests with fixed vectors guard them.
- **New dependencies are justified.** Prefer the Go standard library. A new runtime dependency needs a line in [design section 20](docs/design.md#20-dependency-budget) saying why the standard library cannot do the job. The browser code in `frontend/` has no runtime dependencies at all.

## Check before you push

```
make check            # Go lint and tests with the race detector
make frontend-check   # type-check, ESLint, Prettier
make web-test console-test
make content-check    # notice and message templates
make sdk-test         # all four SDKs
make openapi-lint     # when api/openapi.yaml changed
```

CI runs the same checks on every pull request.

## Commits and pull requests

- Keep each commit to one concern, and each pull request small enough to review in one sitting.
- Write commit messages as a short summary line, then a body that says why the change is needed.
- Do not commit generated files, local config or secrets.
- Add a line to the `Unreleased` section of [CHANGELOG.md](CHANGELOG.md) for anything a user or operator would notice. Mark breaking changes and say what to do about them.
- A maintainer reviews every pull request. Expect questions: they are about the change, not about you.

## Licence

By contributing, you agree that your contributions are licensed under the project's [MIT licence](LICENSE).
