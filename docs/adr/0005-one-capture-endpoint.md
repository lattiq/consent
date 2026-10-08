# ADR 0005: One capture endpoint; event types derived from prior state

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** CAP-6, MAN-2, WDR-1, WDR-2, STO-1

## Context

The PRD names eight consent event types and five actors who can produce them. Exposing a verb per type (give, withdraw, renew, import, change) multiplies endpoints, lets clients record a type that contradicts the prior state, and makes "withdrawing takes no more steps than consenting" a property each client has to honour separately.

## Decision

`POST /v1/captures` takes a principal, actor, channel, method, optional notice, and a list of `(purpose, accept|decline)`. The engine looks at the prior derived state and the purpose's validity and picks the type per the table in design.md section 5. `import` is a field, not a verb. The request is atomic: any refused purpose fails the whole request with every refusal listed.

## Consequences

- Clients cannot write an inconsistent history. A decline on an active consent is a withdrawal whether or not the client knew the state.
- The structural guarantee for WDR-2: the same call, with one field different, is both the grant and the withdrawal.
- `changed` and `renewed` need a definition clients do not control: re-accepting an active until-withdrawn consent is `changed`; re-accepting an active or expired duration consent is `renewed`.
- A client that wants to know what will happen reads the artefact first (`reask_after`, `state`). The engine does not accept a hint.

## Alternatives considered

- **One endpoint per verb (give, withdraw, renew, import, change).** More endpoints, clients can record a type that contradicts the prior state, and equal effort for withdrawal becomes a property every client must honour.
- **Client sends a type hint.** The engine would have to either trust it or ignore it; ignoring it is the same as not accepting it.
