# ADR 0009: Packaging: one binary, a distroless image, Helm and Compose, signed releases

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** design §19, design §20, deploy/README.md

## Context

The product must be easy to run on one host and on Kubernetes, with no assumption about cloud, registry or secrets manager. Operators want to verify what they run.

## Decision

- One static binary (`CGO_ENABLED=0`) holds the server, the jobs and the CLI. Subcommands: `serve`, `migrate`, `config`, `evidence`, `checks`, `keys`, `healthcheck`, `version`.
- The image is distroless static, non-root (uid 65532), with no shell. `consent healthcheck` replaces curl in container health checks.
- Deployments are a Compose file for one host and local use, and a Helm chart for Kubernetes. The chart runs `consent migrate` as a pre-install and pre-upgrade hook.
- A tag `v*` publishes tarballs for linux and darwin on amd64 and arm64, a `SHA256SUMS` file and a multi-arch image pushed to a registry the adopter chooses. Checksums and image are signed with cosign (keyless), and the release carries an SBOM and build provenance.
- Schema migrations only go forward. Rollback means restoring a backup or fixing forward.

## Consequences

- No runtime dependencies besides Postgres. Nothing in the image or chart names a cloud provider.
- Debugging inside the container needs an ephemeral debug container or a copy of the binary on the host.
- Because migrations only go forward and an older server refuses a newer schema, rolling back a release that added a migration means restoring a backup or fixing forward ([deploy/README.md](../../deploy/README.md)).

## Alternatives considered

- **Alpine or Debian base image.** A shell and package manager are attack surface this service does not need.
- **Several binaries (server, worker, CLI).** The jobs run on the leader of the same instances, so a worker binary would add a deployment unit with no benefit.
- **Cloud-specific packaging (CloudFormation, ECS task definitions).** Locks adopters in. Anyone who needs it can wrap the published image.
- **Operator or Helm only.** A one-host Compose path is how most people will try it first.
