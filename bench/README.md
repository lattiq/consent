# Benchmark

A load generator that measures a real `consent serve` process on a real Postgres 16, over HTTP, on one laptop.
Every number below was measured by this program on the machine described here. The 100 million principal
figure in `docs/design.md` is a design target. It was not measured and nothing here extrapolates to it.

## Run it

From the repository root:

```
go run ./bench -seed 300s -measure 20s -workers 16
```

It builds `cmd/consent`, starts an embedded Postgres 16 in a temporary directory, runs `migrate`, creates a
signing key and two API keys, serves `examples/lending/config.yaml`, and then:

1. Seeds principals for the `-seed` time with `-workers` concurrent clients. Each seed request is a
   `POST /v1/captures` that accepts two purposes for a new principal, so seeding exercises the real write path.
2. Waits for the leader to sequence the feed backlog.
3. Runs each measurement for `-measure` with 1 client and with `-workers` clients. Clients are closed loop: each
   sends its next request when the last one returns.

`-measure 0` seeds and reports the feed drain rate only. `-dir` keeps the working directory and `server.log`.

## Results before the sequencer index and batch fix

Run on 2026-10-08. Latencies are measured at the client and include the loopback HTTP round trip. There is no TLS
and no OIDC. Errors are non-2xx responses or failed requests.

Hardware and settings:

| Item | Value |
|---|---|
| Machine | MacBookPro17,1 (`sysctl hw.model`), Apple M1 |
| Cores / RAM | 8 / 8 GB |
| Load during the run | Load average 6 to 7 before the run, from other work on the same machine. Postgres, the server and the load generator all shared the 8 cores. |
| Postgres | 16 (embedded, `fergusstrange/embedded-postgres`), `shared_buffers=512MB`, `max_connections=200`, `effective_cache_size=2GB`, `max_wal_size=2GB`, `fsync` and `synchronous_commit` at their defaults (on) |
| Server | `consent serve`, default pool size, request log at INFO written to a file |
| Dataset after the run | 649,852 principals, 2,599,406 events, database 3.0 GB |

Seeding: 595,675 principals in 300 s through the API (1,986 per second, 16 clients). The count is what the
machine reached in the time limit. It is not a ceiling of the product.

| Measurement | Clients | Requests | Errors | Per second | p50 | p99 | Max |
|---|---|---|---|---|---|---|---|
| Seeding: capture, new principal, accept 2 purposes | 16 | 595,675 | 0 | 1,986 | 7.1 ms | 22.8 ms | 233.4 ms |
| Check, 1 principal x 1 purpose | 1 | 16,856 | 0 | 843 | 1.1 ms | 3.7 ms | 20.1 ms |
| Check, 1 principal x 1 purpose | 16 | 103,482 | 0 | 5,174 | 2.8 ms | 6.8 ms | 136.5 ms |
| Check, 100 principals x 5 purposes | 1 | 204 | 0 | 10 | 91.6 ms | 186.2 ms | 389.3 ms |
| Check, 100 principals x 5 purposes | 16 | 415 | 0 | 21 | 721.3 ms | 1,349.2 ms | 1,380.9 ms |
| Capture, new principal, accept 1 purpose | 1 | 14,064 | 0 | 703 | 1.2 ms | 4.3 ms | 42.6 ms |
| Capture, new principal, accept 1 purpose | 16 | 40,112 | 0 | 2,006 | 7.5 ms | 17.3 ms | 277.1 ms |
| Feed read, 100 items at a random cursor | 1 | 4,740 | 0 | 237 | 3.7 ms | 14.4 ms | 101.1 ms |
| Feed read, 100 items at a random cursor | 16 | 24,597 | 0 | 1,230 | 11.5 ms | 35.4 ms | 153.6 ms |

How to read them:

- A "100 x 5" check returns 500 results and logs 500 check rows in one request. Example config has four purposes,
  so the fifth purpose in the request repeats `loan-offers-sms`. The server accepts and answers it.
- Checks and captures pick principals at random from the 595,675 seeded, so reads are spread over a 3 GB database
  with a 512 MB `shared_buffers` on an 8 GB machine that was also busy.
- The 16-client batch check ran at the machine's CPU limit and its latency is queueing, not service time.

## Findings before the fixes

**The feed sequencer falls behind a large backlog.** After seeding, the leader had about 1.9 million events
to sequence and drained them at roughly 1,000 events per second. A second run seeded 243,911 principals and left a
backlog of 588,244 events; it fell to 483,244 in 2 minutes. A third run with a backlog of 71,080 events drained it
in 8 seconds (8,751 events per second). The drain rate drops as the backlog grows. `Sequence` in
`internal/store/postgres/jobs.go` orders the queue with `ORDER BY u.at, u.event_id LIMIT n`, and
`unsequenced` (migration `0001_init.sql`) had only its primary key on `event_id`, so each batch read the whole
queue.

Consequence for the table above: the feed measurement ran while the backlog was still draining. The feed head was
457,186 when the measurement started, so its random cursors cover only the first 457,186 entries.

**The 100 x 5 batch check cost 92 ms at one client.** A single check took 1.1 ms.

## Results after the fixes

Run on 2026-10-08 with `go run ./bench -seed 60s -measure 8s -workers 16`, on the same laptop. Only the rows the
fixes touch are shown. The batch check rows describe the LATERAL version, which was later replaced; see "Batch check: the design's two statements". The seed is smaller than above so that the run is short, and each measurement ran 8 seconds
instead of 20.

Load during the run: load average 8 to 13 from other work on the machine (it was 6 to 7 for the table above).
Postgres, the server and the load generator shared the 8 cores. Settings and Postgres configuration are as
above. Dataset after the run: 188,241 principals, 752,962 events, database 1.3 GB.

Seeding reached 163,116 principals in 60 s through the API (2,719 per second). When seeding stopped the feed
backlog was 356 events and the leader had sequenced it within 2 seconds. In the run just before the fix, with a
seed of the same length, 208,592 events were queued at the end of seeding and took 49 seconds to drain.

| Measurement | Clients | Requests | Errors | Per second | p50 | p99 | Max |
|---|---|---|---|---|---|---|---|
| Check, 1 principal x 1 purpose | 1 | 24,796 | 0 | 3,100 | 0.3 ms | 0.7 ms | 12.2 ms |
| Check, 1 principal x 1 purpose | 16 | 61,762 | 0 | 7,720 | 2.0 ms | 3.8 ms | 26.4 ms |
| Check, 100 principals x 5 purposes | 1 | 1,602 | 0 | 200 | 4.8 ms | 8.9 ms | 27.6 ms |
| Check, 100 principals x 5 purposes | 16 | 4,785 | 0 | 598 | 25.3 ms | 51.0 ms | 86.1 ms |
| Capture, new principal, accept 1 purpose | 1 | 6,795 | 0 | 849 | 1.0 ms | 3.7 ms | 37.9 ms |
| Capture, new principal, accept 1 purpose | 16 | 18,329 | 0 | 2,291 | 6.2 ms | 20.8 ms | 134.8 ms |
| Feed read, 100 items at a random cursor | 1 | 1,641 | 0 | 205 | 4.8 ms | 13.1 ms | 30.1 ms |
| Feed read, 100 items at a random cursor | 16 | 12,874 | 0 | 1,609 | 9.0 ms | 24.7 ms | 53.5 ms |

For comparison, the run just before the fixes, same seed length, same machine, 8 second measurements, with the
sequencer still draining a 208,592 event backlog during the first rows:

| Measurement | Clients | p50 | p99 |
|---|---|---|---|
| Check, 1 principal x 1 purpose | 1 | 0.3 ms | 1.7 ms |
| Check, 100 principals x 5 purposes | 1 | 48.3 ms | 211.2 ms |
| Check, 100 principals x 5 purposes | 16 | 321.3 ms | 1,138.4 ms |
| Capture, new principal, accept 1 purpose | 1 | 1.2 ms | 9.6 ms |
| Feed read, 100 items at a random cursor | 1 | 2.1 ms | 10.0 ms |

What changed:

- **Sequencer.** `unsequenced_order` on `(at, event_id)` lets the batch read the queue in order without a sort, and
  the sequencer now repeats batches of 1,000 within one tick until a batch is short or 200 ms have passed.
  `TestSequencerRateHoldsWithBacklog` queues 50,000 events and checks that the first batches cost less than three
  times the last and that the query plan uses the index.
- The feed and capture rows are not affected by the sequencer fix. Their differences from the comparison run are load noise: the
  machine's load average was 8 to 13 during this run.

## Batch check: the design's two statements

An earlier version of `Snapshot` (the read behind a check) joined each id through a LATERAL subquery with hash and
merge joins switched off for the transaction, and read ids one pair of statements at a time below 32 ids. That
shaped the plan for this dataset. It was removed. `Snapshot` now does what design section 7, step 3 says: one
`REPEATABLE READ` read-only transaction, one pgx batch of two statements, `principals WHERE id = ANY($1)` and
`consents WHERE principal_id = ANY($1) AND purpose_id = ANY($2)`. No planner settings, no threshold.

Run on 2026-10-08 on the laptop above with `go run ./bench -seed 60s -measure 8s -workers 16`, once with each
version, back to back, with the same load caveat (other work on the machine). The single check row is a one id
`ANY` in the new version and a pair of statements in the old one.

| Measurement | Clients | LATERAL version p50 / p99 | Design version p50 / p99 | Design version per second |
|---|---|---|---|---|
| Check, 1 principal x 1 purpose | 1 | 0.3 ms / 1.0 ms | 0.3 ms / 0.8 ms | 2,973 |
| Check, 1 principal x 1 purpose | 16 | 2.0 ms / 5.0 ms | 2.5 ms / 4.5 ms | 6,114 |
| Check, 100 principals x 5 purposes | 1 | 5.1 ms / 11.3 ms | 46.6 ms / 89.2 ms | 21 |
| Check, 100 principals x 5 purposes | 16 | 28.9 ms / 64.0 ms | 282.9 ms / 429.4 ms | 56 |

Dataset: 159,146 principals, 636,582 events, 851 MB for the design version (180,658 principals, 1.2 GB for the
LATERAL version).

The batch check is about nine times slower at this scale with the design's statements. The single check is unchanged.
Both tables are hash partitioned 64 ways, and 100 random ids land in nearly every partition, so pruning removes
little. With `= ANY` over an array the earlier investigation found the planner choosing a sequential scan of each
partition (about 30 ms for 100 ids at 150,000 principals), which is cheap while a partition holds a few thousand
rows. This run did not capture the plan again. The LATERAL version forced a primary key probe per id and won on this dataset.

This is a laptop-scale result and is not a reason to change the statements. At the design target each of the 64
partitions holds well over a million rows, a sequential scan of every partition costs far more than 100 index
probes, and the planner's cost model chooses the index probes by itself. The 100 million principal figure has not
been measured, so that is a prediction from the planner's costs, not a result. If a smaller deployment finds the batch check too slow, the
remedy is to measure the plan on its own data, not a setting hard coded in the server.

## Not measured

- The 100 million principal design target, and any size beyond 650 thousand principals.
- A separate machine for Postgres, a read replica, TLS, OIDC, or a connection pooler.
- Withdrawal acknowledgement latency, expiry and grace job duration, and the daily digest on a large day.
- Runs on an idle machine. These numbers include contention from other work on the laptop.
