# Deploying

The server is one static binary and a Postgres 16 database. Schema migrations are a separate step that runs before the server starts.

## Settings the deployments rely on

| Setting | Meaning |
| --- | --- |
| `CONSENT_DB_URL` | Postgres connection URL |
| `CONSENT_SIGNING_KEY_FILE` | path to the Ed25519 private key; the process refuses to start without it |
| `--config` | the fiduciary config file; notice files are read relative to it |
| `--addr` | API listener, `:8080` in the image |
| `--metrics-addr` | admin listener serving `/metrics`, `:8081` in the image; never route it outside the cluster |
| `--oidc-issuer`, `--oidc-audience` | enable staff tokens; the server refuses to start with an issuer and no audience |
| `--shutdown-timeout` | whole budget of a graceful shutdown after SIGTERM, 25 s by default; keep it below the pod termination grace period (30 s, set in the chart) and the Compose `stop_grace_period` (30 s) |
| `--shutdown-delay` | after SIGTERM, keep serving with `/readyz` at 503 for this long so the load balancer stops routing; the chart sets 5 s |
| `OTEL_EXPORTER_OTLP_ENDPOINT` and the other `OTEL_*` variables | turn on OpenTelemetry trace and metric export; see [operate.md](../docs/guides/operate.md#telemetry) |

`GET /healthz` and `GET /readyz` are on the API listener.

A revoked API key keeps working for up to 10 s, because each instance caches the keys it has seen for that long.

## Image

```
docker build -t consent:dev --build-arg VERSION=dev .
```

The image is distroless, runs as uid 65532 and has no shell or curl; `consent healthcheck` probes `/healthz` for container healthchecks (Compose uses it), and the chart uses Kubernetes probes.

## Docker Compose

For local use and evaluation. It uses `sslmode=disable` and a default database password. For production read the checklist in [operate.md](../docs/guides/operate.md#production-checklist) first.

Postgres, a one-shot `migrate`, and two server instances, `consent` and `consent-2`, on host ports 8080 and 8085. The admin listener is not published.

```
cd deploy/compose
mkdir -p secrets
docker compose up -d postgres migrate
docker compose run --rm consent keys create signing   # save the private key to secrets/signing.key
docker compose up -d
```

The image runs as user 65532 and compose mounts the key file with its host owner and mode. Make `secrets/signing.key` mode 0640 with group 65532, or mode 0600 owned by 65532.

The config is mounted read-only from `CONSENT_CONFIG_DIR` (default `backend/examples/lending`, expecting `config.yaml` inside). Set `POSTGRES_PASSWORD` outside local use.

## Docker Compose quickstart

`compose/quickstart.yml` is for trying the API on one machine, not for running it. It starts Postgres, a setup step that migrates and creates a signing key and a demo key on first run, and one server with `--docs`. The setup step prints a link to `/docs` that carries the demo key. It builds the `quickstart` target of the Dockerfile, which adds a shell for the setup step to the server binary; that image is never published. The port is bound to 127.0.0.1. Run it with `make quickstart` and remove it, keys included, with `make quickstart-down`.

## Helm

Create the two Secrets first; the migrate hook runs before the chart's own resources.

```
kubectl create secret generic consent-db --from-literal=url='postgres://...'
kubectl create secret generic consent-signing --from-file=signing.key
helm install consent deploy/helm/consent --set-file config.file=config.yaml
```

The chart runs `consent migrate` as a pre-install and pre-upgrade hook, so a new version migrates before any pod rolls. Notice files go under `config.files`, keyed by path relative to the config. Set `serviceMonitor.enabled` for the Prometheus Operator and `autoscaling.enabled` for the HPA.

Leader election needs a direct (non-pooled-by-transaction) Postgres connection: advisory locks are session-scoped, so do not point `CONSENT_DB_URL` at PgBouncer in transaction mode.

## Secrets

The database URL and the signing key are plain Kubernetes Secrets or bind-mounted files here. In production, deliver them from your secrets manager: the External Secrets Operator or the Secrets Store CSI driver can create the two Secrets the chart expects (`consent-db`, `consent-signing`) from Vault, AWS Secrets Manager, GCP Secret Manager or Azure Key Vault. The chart only references the Secrets by name.

## Alerts

`prometheus/alerts.yaml` is a rule file. Symptom alerts: instance down, no leader, feed lag growing, stop events unacknowledged for an hour, check 5xx rate above 1%, check p99 latency above 32 ms, and a failing config reload. A second group records the check error ratio and alerts on error-budget burn (see Suggested SLOs in [operate.md](../docs/guides/operate.md#suggested-slos)). Tune the stop window to the fiduciary's stop SLA.

## Release

Tags `v*` build `linux` and `darwin` binaries for `amd64` and `arm64` and attach them to a GitHub release with `SHA256SUMS`, its cosign bundle `SHA256SUMS.sigstore.json` and an SPDX SBOM. The multi-arch image is pushed only if a registry is given: set the repository variable `IMAGE_REGISTRY` (for example `ghcr.io/org/consent`) or pass `registry` to the workflow manually. Without one the image builds and is discarded. When pushed, the image is signed with cosign and carries a build provenance attestation.

### Verify a release

Replace `OWNER/REPO` with the repository that published the release.

```
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity-regexp '^https://github.com/OWNER/REPO/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
cosign verify ghcr.io/OWNER/REPO/consent:v1.2.3 \
  --certificate-identity-regexp '^https://github.com/OWNER/REPO/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify consent_v1.2.3_linux_amd64.tar.gz --repo OWNER/REPO
```

## Upgrade and rollback

Upgrade: back up the database, deploy the new image. The Helm hook, or `docker compose run --rm migrate`, applies the migrations before any instance rolls. Roll instances one at a time.

Migrations only go forward, so rollback depends on what the release changed:

- The release added no migration: deploy the previous image.
- The release added a migration: the previous server refuses to start against the newer schema, even when the change is additive. Fix forward, or restore the backup taken before the upgrade and deploy the previous image. Events written after that backup are lost; see "After a real restore" in [operate.md](../docs/guides/operate.md#backup-and-recovery).
- Fixing forward means shipping a new release that corrects the problem.

Test the upgrade in staging against a restored copy of production first. Check which migrations the release adds before you upgrade.
