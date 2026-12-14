# ADR 0012: Package layout by layer

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** design §21, design §3

## Context

Go services are often laid out by domain, with handler, service and repository files side by side. This service has one domain, consent, and a small number of layers with a strict dependency direction that tests rely on.

## Decision

Packages are grouped by layer under `backend/internal/`: `api` (HTTP), `engine` (rules), `store` (interface) and `store/postgres` (implementation), plus `consent` (pure domain types and functions), `config`, `notice`, `jcs`, `sign`, `evidence`, `auth`, `jobs` and `obs` (the log handler and the opt-in tracing setup; the other packages use it only to start spans). The direction is `api -> engine -> store`. `evidence` depends only on `consent`, `jcs` and `sign`, so the CLI and the Go SDK can verify without a database. Interfaces are declared by the consumer, and a consumer takes only the methods it uses.

## Consequences

- The verifier stays free of server code, which is what offline verification needs.
- A change to one feature touches several packages.
- A new domain would justify a new top-level package; this ADR does not forbid one.

## Alternatives considered

- **Package per domain (`consent/{handler,service,repository}`).** With one domain this is one package holding everything, which loses the dependency boundaries above.
- **Flat `backend/internal/` with no layers.** Easier at first, but the evidence package must not import the store, and a flat layout does not enforce that.
