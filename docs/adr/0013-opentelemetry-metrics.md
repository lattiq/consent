# ADR 0013: OpenTelemetry for metrics, with a Prometheus exporter

**Status:** Accepted  
**Date:** 2026-12-14  
**Related:** design §18, design §20, supersedes the Metrics row of [ADR 0010](0010-stack-and-dependencies.md)

## Context

ADR 0010 chose the Prometheus client for metrics and OpenTelemetry for opt-in tracing. That left two instrumentation APIs in the code, metric names of our own (`consent_http_requests_total{route}`) that match no convention, and no way to send metrics to an OpenTelemetry collector without a scraper in between. Operators of the open-source release run either Prometheus or an OpenTelemetry collector, often both.

## Decision

All instruments are made with the OpenTelemetry metrics API, on one meter provider that shares the trace resource.

- Names and attributes follow the OpenTelemetry semantic conventions where one exists: `http.server.request.duration`, `http.server.active_requests`, `db.client.operation.duration`, `db.client.connection.*`, `go.*`. The server's own instruments are `consent.*` with units set.
- The admin listener keeps serving `GET /metrics` in Prometheus text, through the OpenTelemetry Prometheus exporter. Names are translated the standard way (`http_server_request_duration_seconds`). Scraping still works with no collector.
- OTLP push for metrics is opt-in, enabled by the same settings as traces: `--otlp-endpoint` or the standard `OTEL_EXPORTER_OTLP_*` variables, over http/protobuf or gRPC.
- The Prometheus client is used only for the scrape handler behind the exporter, never for instruments.
- Logs stay `log/slog` on stdout with the resource keys (`service.name` and so on). OTLP log export is not added for v0.1: stdout is collected by every platform, and the slog bridge would add a module for no field we lack.

## Consequences

- One instrumentation API. The same values reach Prometheus and OTLP.
- Breaking for anyone scraping a pre-release build: every `consent_http_*` and `consent_db_pool_*` series is renamed, `consent_job_runs_total` becomes the count of `consent_job_duration_seconds`, and labels gain namespaces (`consent_system` instead of `system`). `deploy/prometheus/alerts.yaml` is updated to match. The old `job` label also clashed with Prometheus's own `job` target label; `consent_job_name` does not.
- HTTP latency uses the convention's buckets. The check latency alert moves from 32 ms to 25 ms, a bucket bound.
- `process_*` metrics from the Prometheus process collector are gone. The `go.*` runtime metrics replace the Go collector; process CPU and memory come from the platform (cAdvisor, node exporter).
- More modules in the binary: the metrics SDK, the Prometheus exporter and the OTLP metric exporters. design §20 lists each.

## Alternatives considered

- **Keep the Prometheus client, add an OTLP bridge.** Two APIs stay, and names stay outside the conventions.
- **OTLP push only.** Every operator would need a collector to see any metric. Pull on a private port is what Kubernetes and Prometheus users already run.
- **Keep the old metric names through views.** Possible, but it keeps names nobody else uses. v0.1 is the cheapest moment to rename.
