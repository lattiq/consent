# ADR 0003: Per-principal hash chain, JCS without floats, detached Ed25519 JWS with key validity windows

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** STO-4, STO-7, STO-8

## Context

Tampering must be detectable by someone who holds only an export and a public key. A single global chain would serialise every write in the install. Canonicalisation has to be reproducible from what Postgres stores, and `jsonb` does not preserve the text of floating-point numbers. A retired signing key that verifies forever would let a leaked old key forge documents dated today.

## Decision

- Each principal has its own chain: event `n` carries `prev = hash(event n-1)`; `principals.head` is the latest hash. The fiduciary's own chain (`principal = ""`) carries config events and the daily `checks_digest`.
- `hash = sha256(JCS(doc))` per RFC 8785, where documents contain only strings, integers in `[-(2^53 - 1), 2^53 - 1]`, booleans, null, objects and arrays. Floats and larger integers are refused at capture (`custom` values included). This makes JCS small enough to implement in-house, exactly reproducible from `jsonb`, and identical in every RFC 8785 implementation including those that parse numbers as doubles.
- Optional objects are omitted rather than written as `null`, so a document has one canonical shape.
- Artefacts and exports carry a detached compact JWS (RFC 7515, RFC 7797 `b64:false`), `alg EdDSA`, over `JCS(document without "signature")`. Public keys are served as a JWK set in which each key carries `created_at` and, when retired, `retired_at`; a verifier accepts a signature only when the document's `as_of` or `exported_at` falls inside that window.

## Consequences

- Writes for different principals are independent; a chain verifies in isolation.
- Cross-principal ordering is not proven by the chain. The feed `seq` orders events operationally, not evidentially; a dispute is about one person.
- Verifiers rebuild the payload, so a document is self-describing and no second copy travels.
- What the chain proves: that the events in the database are the events in an earlier signed artefact or export, or that they differ. A writer with database access can rewrite a chain consistently; the defence is signed artefacts and periodic exports held outside the database (design §11, threat model).
- Retiring a key is the response to a suspected leak: documents it signed before `retired_at` keep verifying, anything dated after does not.
- Any change to the normalisation or canonicalisation rules invalidates stored hashes; both are frozen by this ADR and by tests with fixed vectors.

## Amendment 2026-10-08

The design review changed this ADR before any release: the restricted integer range and refusal of floats, and key validity windows in place of keys that verify forever, were added. The text above is the amended decision. No earlier version shipped, so stored hashes are unaffected.

## Alternatives considered

- **One global chain.** Serialises every write in the install.
- **Floats allowed in documents.** `jsonb` does not preserve the text of floating-point numbers, so hashes could not be reproduced from what Postgres stores.
- **Signing keys that verify forever.** A leaked old key could forge documents dated today.
- **Third-party JCS or JWS libraries.** The restricted value set makes JCS small and exact; a library would accept inputs we must refuse.
