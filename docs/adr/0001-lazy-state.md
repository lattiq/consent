# ADR 0001: State is derived at read time, not fanned out on publish

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** MAN-3, MAN-4, USE-1

## Context

Publishing a purpose version that needs re-consent affects every principal with a consent to an earlier version: tens of millions of rows. Expiry affects every duration consent on its own clock. A design that rewrites rows on publish or ticks rows at expiry has an unbounded write at an unpredictable moment, and the check path would depend on that write having happened.

## Decision

`consents` stores a coarse `base` (given, declined, withdrawn, expired, superseded) and the `purpose_version` and `expires_at` fixed at capture. The visible state is computed on every read from `base`, the clock and an in-memory per-purpose version history (`supersededAt`). Publishing writes one `config_versions` row and one event. The expiry and grace jobs later rewrite rows in batches and append `expired` and `superseded` events, so stored and derived answers converge; the derived answer is authoritative in between.

## Consequences

- Publish is O(1) in principals. A check needs no job to have run.
- Two code paths (job and read) must agree; `consent.Derive` is the single implementation both call, and the property tests in W3 assert equality.
- `expired` and `superseded` events are appended when validity is lost, not when the state began. The artefact and the feed each tell the truth for their reader.
- A supersession point is a config version's `published_at`; moving clocks on the publishing instance moves the grace window. Published_at is database time, not instance time.

## Alternatives considered

- **Rewrite rows on publish and tick rows at expiry.** Simple reads, but an unbounded write at an unpredictable moment, and a check would depend on the write having happened.
