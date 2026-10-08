# ADR 0002: Feed order is assigned by a sequencer job into an insert-only feed table

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** WDR-6, Downstream: Sync

## Context

A cursor feed needs a gap-free, commit-ordered number. A Postgres sequence taken at insert does not give that: transaction A can take 100, B take 101 and commit first, a reader advances to 101, then A commits 100 and is never seen. The two standard fixes are a global advisory lock held across the writing transaction, which serialises every capture on commit latency, or an outbox sequencer. An earlier draft sequenced by updating a `seq` column on `events`; see Alternatives considered.

## Decision

- `events` is append-only in fact, not just by convention: the app role has `INSERT` and `SELECT` on it and nothing else, and no code path updates it.
- The capture transaction also inserts the event id into a small `unsequenced` queue. Every 250 ms the leader drains the queue in one transaction: it inserts `feed(seq, event_id, purpose_id, type, to_system, at)` rows numbered `max(seq) + 1 ..` in `(at, event_id)` order, inserts `pending_acks` rows for stop events per mapped system, and deletes the queue rows. `feed` is insert-only under the same grants as `events`.
- Readers query `feed` by `seq` window and join `events` for documents. `feed` carries the three filter columns (`purpose_id`, `type`, `to_system`) with their own indexes so a system mapped to a quiet purpose does not scan other systems' events.
- Every read is bounded to `cursor < seq <= cursor + 100000` and always returns a `next_cursor`, so a sparse reader advances through quiet stretches at one request per 100,000 events instead of stalling on an empty page.

## Consequences

- Feed latency is bounded by the tick plus commit; the check path never waits on it.
- One extra small insert per capture and a short-lived queue row; `feed` adds about 80 bytes and four btree entries per event.
- If the leader is down the feed pauses; cursors stay valid and nothing is lost. A second leader during a lock hand-over serialises on the job fence (design §15) and the queue drain is idempotent: a row is either in the queue or in `feed`.
- `seq` is not part of the hashed event document, so it does not touch evidence.

## Alternatives considered

- **Postgres sequence taken at insert.** Not gap-free in commit order: transaction A can take 100, B take 101 and commit first, a reader advances to 101, then A commits and is never seen.
- **Global advisory lock held across the writing transaction.** Correct and simpler, but it caps captures at roughly 1 / commit latency, a few hundred per second on managed Postgres. We did not want a global serialisation point in a system whose stated bar is "add instances".
- **Update a `seq` column on `events`.** The first draft. It made the evidence table updatable and left one dead tuple per event.
