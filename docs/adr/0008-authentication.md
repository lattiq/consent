# ADR 0008: Authentication: bearer system keys and direct OIDC for staff

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** STO-2, STO-6, DEF-6, design §13

## Context

Two kinds of caller reach the API. Downstream systems and the fiduciary's own backends call machine to machine. Staff use the console and the CLI. The product is deployed by many fiduciaries, each with its own identity provider, so it cannot depend on one hosted identity service. Every SDK, and curl, must be able to call the API without special tooling.

## Decision

- Systems authenticate with a bearer key `ck_<id>_<secret>`. The server stores `sha256(secret)` and looks the row up by id and hash. Secrets are 256 random bits, so a fast hash is enough. Each key belongs to one system and has scopes (`capture`, `check`, `feed`, `read`). The `system` recorded on events, checks and acknowledgements comes from the key, never the body. TLS is the operator's, terminated at the gateway. Mutual TLS at the gateway is an optional extra.
- Staff authenticate with an OIDC bearer JWT, verified in the server against one configured issuer and audience (`go-oidc`). A configured claim carries one of four fixed roles (`administrator`, `compliance_owner`, `operator`, `auditor`). The server refuses to start with an issuer and no audience. If the issuer is unreachable the answer is 503, never 401 and never allow.
- Keys are created and revoked with the CLI against the database. There is no key API in v1.
- A revoked key works for up to 10 s on an instance that cached it.

## Consequences

- No signing code is needed in any SDK, and curl works.
- A leaked key is usable from anywhere until revoked, since there is no request signature or channel binding. Scope keys narrowly, one per system.
- Staff identity is whatever the adopter's IdP issues. The product has no user database and no login screen.
- The role set is fixed. A fiduciary maps IdP groups to the roles in the IdP, by putting the role in the configured claim.

## Alternatives considered

- **HMAC-signed requests.** Replay resistance and no bearer secret on the wire, but signing code in four SDKs, canonical request rules to get wrong, and no curl. TLS already protects the secret in transit.
- **A broker or token introspection (RFC 7662) in front of the API.** It would tie every deployment to a hosted identity service and add a network call to the check path or the staff path. The product is meant to run with only Postgres and an optional IdP. A pluggable verifier was considered and left out: it adds an interface nobody needs yet.
- **Local staff accounts with passwords.** Makes the product a credential store. Rejected.
