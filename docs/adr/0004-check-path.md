# ADR 0004: Checks read the primary, cache nothing but config, log synchronously, and are anchored daily

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** USE rules, STO-5

## Context

The PRD says a withdrawal is never answered as valid afterwards, and that every check is recorded. Both pull against the obvious performance levers: caching consent state and writing the log asynchronously. The log is also the one evidence table the application can delete from, which the review held against the PRD's tamper-evidence claim.

## Decision

- A check reads `principals` and `consents` from the primary by primary key, in one `REPEATABLE READ` transaction so the two reads are one snapshot. No consent state is cached in process or anywhere else. Config and API keys are cached and invalidated by NOTIFY.
- Results are inserted into `checks` with one multi-row statement; the response is sent only after that commits. A failed log means a 503, never an unlogged answer.
- `checks` is a separate table, range-partitioned by month and hash-partitioned 16 ways by principal inside each month, not chained events. Chaining would take the principal row lock on every check and append to the evidence table at check rate.
- Once a day the digest job appends a `checks_digest` event on the fiduciary chain carrying the row count and a hash over the closed day's rows in a fixed order. The digest is chained and signed with everything else; `consent checks verify <day>` recomputes it.

## Consequences

- Read-your-writes holds across instances by construction; there is no invalidation protocol to get wrong.
- The primary serves all check reads. Point lookups scale to the tens of thousands per second on one node; the benchmark publishes the measured number.
- Check logging is write-heavy at scale. The partitioned table and the store interface isolate it; moving it to its own database is a store change, not an engine change.
- Deleting or altering check rows after their day is digested is detectable from any export of the fiduciary chain; rows of the current day are not yet anchored. Dropping a whole month per retention is visible as well, and expected.
- The hot path budget is two primary-key reads and one insert, which is how p99 under 10 ms is reached without a cache.

## Alternatives considered

- **Cache consent state in process.** A withdrawal on one instance could be answered as valid by another.
- **Read from a replica.** Replication lag has the same effect.
- **Log checks asynchronously.** An answer could be sent that was never recorded.
- **Chain every check as an event.** Takes the principal row lock on each check and appends to the evidence table at check rate.
