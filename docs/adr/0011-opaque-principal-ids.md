# ADR 0011: Principal ids are opaque pseudonyms

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** STO rules, CAP-4, design §1, design §2

## Context

The product stores a `principal` string chosen by the fiduciary. It appears in `principals`, `events`, `feed` and `checks`, in evidence exports and in the console. Evidence is long-lived and append-only, so a value written once cannot be erased from the chain. A phone number or email used as an id would put contact details in every one of those places for good.

## Decision

- A principal id is an opaque pseudonym. It must not be a phone number, an email address, a name or a government number.
- Use an internal customer id. If the only stable key you have is a contact detail, derive the id with a keyed hash: HMAC-SHA-256 with a secret the fiduciary holds, truncated or encoded as you like. Keep the secret out of this product. A bare SHA-256 of a phone number can be reversed by trying every number, so it is not pseudonymous.
- The server does not hash ids. It accepts only `[A-Za-z0-9._:@-]{1,128}`. The optional `policy.principal_id_pattern` (an RE2 expression the whole id must match) rejects anything else with 422 `principal_invalid`. Set it to the shape your pseudonyms have, for example `[a-f0-9]{32}` for the HMAC above, and a phone number or email cannot get in.
- Guardian ids, operator subjects, verification references and `custom` values follow the same rule. Under the DPDP Act they remain personal data whenever the fiduciary can link them to a person, and erasing that link is the fiduciary's duty, done in the fiduciary's systems.
- Logs never carry a principal id at info level.

## Consequences

- Evidence stays verifiable after the fiduciary deletes the link between id and person.
- Adopters must run one more mapping step. Documented in the integration guide.
- Without `principal_id_pattern`, nothing stops a caller from sending a phone number or email: the default alphabet allows both. Set the pattern. This ADR and the integration guide are the other control.

## Alternatives considered

- **Hash on the server.** The server would need the secret, and a key change would change every id.
- **Accept any id and warn in docs only.** The mistake is cheap to make and impossible to fix in an append-only chain.
- **Store contact details in a separate erasable table.** Adds erasure workflows the product leaves out of scope in v1.
