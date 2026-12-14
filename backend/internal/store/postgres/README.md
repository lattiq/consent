# store/postgres

The pgx v5 implementation of `store.Store` (design.md section 4 is the schema, sections 7, 8, 11, 15 the behaviour).

## Wiring

- `Migrate(ctx, url, appRole)` runs as the schema owner: applies pending `migrations/*.sql` under an advisory lock (safe to run from several processes), records each in `schema_migrations`, creates `appRole` NOLOGIN if absent and grants it SELECT and INSERT only on `events` and `feed`, full DML elsewhere. It refuses a database that is newer than the binary (`ErrSchemaNewer`). `MigratePool` is the same on a pool you own.
- `Open(ctx, Options{URL, ReplicaURL, MaxConns})` connects as the app role and refuses a schema that is ahead (`ErrSchemaNewer`) or behind (`ErrSchemaBehind`). The replica, when set, serves `ListConsents`, `ChecksOf`, `DigestDay` and the reads of `ComputeStats`; everything on the check and capture path reads the primary.
- Pool sizing: a capture holds one connection for one short transaction; `TryLead` keeps one connection for the lease; each `Subscribe` keeps one. Size `MaxConns` at expected concurrent requests plus two.
- `Subscribe(ctx, channel)` LISTENs on a dedicated connection and signals on every notification and on every (re)connect; `Watch` is `Subscribe(ctx, "config")`, which `Publish` raises after commit.

## Partitions

`principals` and `consents` are hash-partitioned 64 ways in `0001_init.sql` (`Partitions`). `checks` is range-partitioned by month; each month is a parent `checks_YYYY_MM` hash-partitioned 16 ways by principal (`CheckLeaves`). The first migration creates the current and next month; the partitions job calls `EnsureCheckPartition(month)`, which runs the `SECURITY DEFINER` function `ensure_check_partition(date)` so the app role can add a month without owning `checks`. A check logged into a month with no partition fails, which the caller surfaces as 503: nothing is served unlogged. The fiduciary drops old months itself.

## Adding a migration

Add `migrations/NNNN_name.sql` with the next dense number; it runs in one transaction, as one multi-statement script, and is recorded with `Partitions`. Grants are reapplied after every run, so a new table needs a line in `grant` (migrate.go). Never add a statement that updates or deletes from `events` or `feed`.

## Tests

```
go test -race ./internal/store/postgres/...
```

The suite starts one embedded Postgres 16 (`fergusstrange/embedded-postgres`), migrates a template database once and clones it per test. The first run downloads the binary into `~/.embedded-postgres-go`; after that the package runs in about 22 s under `-race` on this machine. Tests run by default, no build tag.

## Measured on this machine (Apple Silicon laptop, embedded Postgres 16.9, `-race`)

Append (`TestAppendDifferentPrincipalsRunConcurrently`):

- one append, median of 50: 1.0 ms; 50 sequential: 51 ms
- 50 parallel appends to 50 principals: 12.6 ms, 12.8x one append (4x faster than sequential; the pool, not the lock, is the limit)
- 50 goroutines on one principal serialise to n = 1..50 with an unbroken chain (`TestAppendSerialisesOnePrincipal`)

LogChecks (`TestLogChecksInsertVersusCopy`, mean of 20 after a warm-up call):

| rows | one unnest INSERT | pgx CopyFrom |
| --- | --- | --- |
| 5 | 174 us | 196 us |
| 500 | 2.3 ms | 2.9 ms |
| 5000 | 21.4 ms | 19.2 ms |

`LogChecks` uses the unnest INSERT: it wins at every request size that occurs (a check is 1 to 1000 principals times 1 to 50 purposes, and the common case is a handful of rows) and carries any batch through six array parameters. COPY pays a fixed cost per statement and only pulls ahead past a few thousand rows.

## Notes

- `events.hash` is computed by the store as `sha256(JCS(doc))`; `Append` refuses a write set whose events do not link from the locked head to the new head (`ErrChain`), so a stale job candidate can never break a chain.
- `idempotency.response` is jsonb, so a replayed body is JSON-normalised, not byte-identical.
- A consent row carries the notice id, version and language; the notice hash comes from the config version.
