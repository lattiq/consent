# ADR 0010: Stack and dependency budget

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** design §20, design §3

## Context

The product is security evidence software. Every dependency is code that can break the hash rules, leak a secret or fail a supply-chain check. The server has to run as one small binary, and the hot path has a 10 ms budget.

## Decision

Standard library first. Runtime modules are limited to the list in design §20: pgx, go-oidc, goccy/go-yaml, jsonschema, the Prometheus client, OpenTelemetry (for opt-in tracing) and `golang.org/x/time/rate` (for the opt-in rate limiter). Specific choices:

| Area | Choice |
| --- | --- |
| HTTP routing | `net/http` `ServeMux` with Go 1.22 patterns and a route table that records scopes and roles per route |
| Database | pgx v5, hand-written SQL, no ORM |
| Migrations | an embedded forward-only migrator with an advisory lock, under 200 lines |
| CLI | stdlib `flag` with a small subcommand dispatcher |
| Process config | flags, each with a `CONSENT_<FLAG>` environment default; a flag beats the environment |
| Metrics | Prometheus text on a private admin listener (pull) |
| Tracing | OpenTelemetry API, SDK and OTLP/HTTP exporter, opt-in, off by default. Spans are made in `backend/internal/obs`, not with `otelhttp`, so the URL (which holds principal ids) is never recorded |
| Rate limiting | `golang.org/x/time/rate` token buckets, opt-in, per client address and per caller. A gateway remains the place for global limits |
| Errors | RFC 9457 `application/problem+json` with lower_snake `type` slugs |
| Logging | `log/slog`, JSON or text on stdout, with request and trace ids added from the context |

Adding a runtime module needs a line in design §20 stating why the standard library cannot do the job.

## Consequences

- A small supply-chain surface and no framework upgrades to track.
- We write and test things a framework would give for free: routing table, migrator, flag dispatch. They are small and covered by tests.
- No shell completion or generated CLI docs.
- Operators who run an OpenTelemetry collector scrape `/metrics` with its Prometheus receiver, or enable the opt-in tracing export.
- The OpenTelemetry modules add a large, mostly transitive, set of packages to the binary even when tracing is off. They are the one place this stance bends. The evidence chain, check path and capture rules do not import them except through `backend/internal/obs`, and a failing exporter drops spans without touching a request.

## Alternatives considered

- **gin or chi.** Pattern routing is in the standard library since Go 1.22. A framework adds a dependency tree and its own conventions for no feature we use.
- **GORM.** Advisory locks, `REPEATABLE READ` snapshots, per-table grants that make `events` insert-only, partitioned tables and batched inserts are not expressible, or not clearly so, through an ORM.
- **golang-migrate or goose.** Sound tools. We need the advisory lock, the "refuse a newer schema" check and the role grants in one step, and the own migrator is smaller than the glue.
- **Cobra and viper.** Completions and generated docs for a dozen dependencies. The binary has under ten subcommands. Revisit if the command set grows.
- **OTLP push as the only telemetry.** Needs a collector for any metrics at all. Pull is what Prometheus and Kubernetes operators already run.
- **A different error envelope.** The OpenAPI contract and four SDKs rely on problem+json, which is a standard.

## Amendment 2026-12-14

The Metrics row is superseded by [ADR 0013](0013-opentelemetry-metrics.md): metrics use the OpenTelemetry metrics API, served as Prometheus text on the same private admin listener through the OpenTelemetry Prometheus exporter, with optional OTLP push. Tracing now also honours the standard `OTEL_*` variables and can use gRPC. The Prometheus client remains only as the exporter's scrape handler. The consequence "operators who run an OpenTelemetry collector scrape `/metrics`" still holds; they can now receive OTLP instead.
