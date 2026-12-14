# Operate

**Audience:** operators who deploy and run the server.  
**Scope:** deployment, keys, backup and recovery, monitoring, SLOs and upgrades.

The server is one static binary and a Postgres 16 database. Several instances can run against the same database; one of them is the leader and runs the background jobs.

## Deploy

Concrete steps for Docker Compose and Helm are in [deploy/README.md](../../deploy/README.md). Neither has been run yet against a Docker daemon or a cluster, so treat them as a starting point and test them in staging. The same steps work on any host without containers, as in the [quickstart](../../README.md):

1. Create the database. Run `consent migrate` as the schema owner. It creates the role `consent_app`, which can append to `events` and `feed` but cannot update, delete or truncate them, and has the ordinary rights on every other table.
2. Give `consent_app` a login and a strong password. Run `consent serve` as that role, so a bug in the server cannot rewrite evidence.
3. Create the signing key once, with `consent keys create signing`. Put the private key in a secret store and hand it to the process as a file (`--signing-key-uri file://<path>`, or `--signing-key-file`) or in an environment variable (`--signing-key-uri env://<NAME>`, or `CONSENT_SIGNING_KEY`). The server refuses to start without a signing key that is registered in the database.
4. Start two or more instances behind a load balancer. Leader election uses Postgres advisory locks, which are tied to a session: connect directly or through a pooler in session mode, never PgBouncer in transaction mode.
5. Route the API listener (`--addr`, `:8080`) to your systems and to staff. Keep the admin listener (`--metrics-addr`, `127.0.0.1:9090`) private: it serves `/metrics`, and the labels name your systems and show volumes.
6. Set `--oidc-issuer` and `--oidc-audience` to enable staff tokens. Without them only API keys work.

Every flag has an environment variable of the form `CONSENT_<FLAG>`: `--db-url` is `CONSENT_DB_URL`. A flag on the command line wins. `consent healthcheck` probes `/healthz` on the local listener for container health checks.

## Server settings

`consent serve` takes the flags below. Every flag has an environment variable `CONSENT_<FLAG>` (dashes become underscores). A flag on the command line wins. These are the server's own settings; the fiduciary's purposes and notices are the [config](config.md). `consent serve --print-config` prints the resolved values as JSON, with database passwords hidden, and exits. The server logs a warning, naming only the variable, for each `CONSENT_*` variable it does not recognise.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--db-url` | none, required | Postgres URL of the primary, connecting as the app role |
| `--replica-url` | none | Read replica for listings, stats and exports |
| `--signing-key-uri` | none | Where the signing key is: `file://<path>` or `env://<NAME>`, holding a PKCS#8 PEM Ed25519 key |
| `--signing-key-file` | none | Same as `--signing-key-uri file://<path>`. Give one of the two. With neither, the PEM in `CONSENT_SIGNING_KEY` is used |
| `--config` | none | Fiduciary config file, published on start only if no version exists |
| `--content-dir` | built in | Shipped notice and message content |
| `--addr` | `:8080` | API listen address |
| `--metrics-addr` | `127.0.0.1:9090` | Admin listener for `/metrics`. Keep it private |
| `--oidc-issuer`, `--oidc-audience`, `--roles-claim` | none, none, `roles` | Staff tokens. The issuer needs the audience |
| `--shutdown-timeout` | `25s` | Time to drain requests and jobs after SIGTERM. A fifth of it is kept for flushing traces and closing the database, so draining gets four fifths |
| `--read-timeout` | `30s` | Longest time to read a request. At least `1s` |
| `--write-timeout` | `45s` | Longest time to write a response. At least `30s`, the request deadline |
| `--idle-timeout` | `2m` | Longest idle wait on a kept-alive connection. At least `1s` |
| `--environment` | none | Deployment name, such as `staging`, added to every log line and trace |
| `--print-config` | off | Print the resolved settings and exit |

### Logs

Logs go to stdout as one record per line, with `service`, `version` and `environment` on every record. A record written while handling a request also carries `request_id`, and `trace_id` and `span_id` when tracing is on.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--log-level` | `info` | `debug`, `info`, `warn` or `error` |
| `--log-format` | `json` | `json` or `text` |

Each request is logged as `api.Server request completed`, with a `request` group (`method`, `route`, `status`, `system` or `subject`) and a `duration`. The level follows the status: Debug for 2xx and 3xx and for 404, Warn for other 4xx, Error for 5xx. At the default level you therefore see only failures; run with `--log-level debug` to see every request. A failed background job is logged at Error as `jobs.Runner job errored`. A panic in a handler is logged at Error with its stack, answered with a 500 problem and counted as a 500; the process keeps running. Principal ids, keys and tokens are never logged.

A request may send its own `X-Request-Id` of 1 to 64 characters from `[A-Za-z0-9._-]`. The server uses and echoes it, so a gateway's id joins to ours. Otherwise it makes one.

### Database pool

| Flag | Default | Meaning |
| --- | --- | --- |
| `--db-max-conns` | `max(4, CPUs)` | Connections per pool. The replica gets its own pool of the same size |
| `--db-conn-max-lifetime` | `1h` | Retire a connection after this long |
| `--db-conn-max-idle-time` | `30m` | Close a connection idle this long |

Size the pool for the instances you run: instances times `--db-max-conns` must stay under Postgres `max_connections`, with room for `migrate`, backups and your own tools. Watch `consent_db_pool_empty_acquires_total` and `consent_db_pool_acquire_wait_seconds_total`. If they climb, requests are waiting for a connection: raise the pool, or add an instance. `consent_db_pool_connections{pool,state}` and `consent_db_pool_max_connections{pool}` show use against the limit.

### Tracing

Off by default. With `--otlp-endpoint` set, the server exports OpenTelemetry traces over OTLP/HTTP.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--otlp-endpoint` | none | Collector URL, such as `http://localhost:4318`. Empty turns tracing off and builds no exporter |
| `--trace-sample-ratio` | `0.1` | Fraction of new traces recorded, 0 to 1. A request that arrives with a sampled `traceparent` is always followed |

Spans cover each API request (named `api.<route>`, with the method and route only, never the URL), `engine.Capture`, `engine.Check`, `engine.Feed`, each background job run and each database query (statement text, never arguments). Sampling is decided at the start of a trace, so errors are kept at the same ratio as everything else. Tracing never gates a request or the evidence chain: a collector that is down drops spans and nothing else changes.

### Rate limiting

Off by default. The limits are per instance, so with N instances the effective limit is N times the setting. Use your gateway for a global limit; this is a second line of defence, mainly against credential guessing.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--rate-limit-ip` | `0` (off) | Requests per second from one client address, checked before the credential |
| `--rate-limit-ip-burst` | twice the rate, at least 1 | Burst for the address limit |
| `--rate-limit-caller` | `0` (off) | Requests per second for one system or staff subject, checked after the credential |
| `--rate-limit-caller-burst` | twice the rate, at least 1 | Burst for the caller limit |
| `--rate-limit-ip-header` | none | Header a trusted proxy sets with the client address, such as `X-Real-IP`. The last address in it is used. Without it the connection's address is used, which behind a load balancer is the balancer |

A request over a limit gets 429 with problem `rate_limited` and a `Retry-After` in whole seconds. The SDKs wait that long and retry (twice by default). A client whose address cannot be read is let through, and a full limiter table lets new clients through rather than growing: the limiter fails open. Set `--rate-limit-ip-header` only when a proxy you control overwrites that header, or a client could pick its own address. `/healthz`, `/readyz` and `/v1/jwks` are not limited.

## Production checklist

Before real data:

- [ ] Postgres runs with storage encryption, is not reachable from the internet, and has managed credentials.
- [ ] `CONSENT_DB_URL` uses `sslmode=verify-full` (or `verify-ca`) with the CA certificate mounted. Never `sslmode=disable` outside local use; the Compose file ships with it for local runs only.
- [ ] The server runs as `consent_app`, not the schema owner.
- [ ] TLS terminates at a gateway in front of the API listener. The admin listener (`/metrics`) is not routed outside the cluster.
- [ ] The signing key is in a secret store, mounted as a file with mode 0600 or 0640. Its backup is separate from the database backup.
- [ ] One API key per system, with the fewest scopes. No key shared between systems.
- [ ] Staff tokens are on (`--oidc-issuer`, `--oidc-audience`) and roles are assigned in your identity provider.
- [ ] Backups are encrypted, point-in-time recovery is on, and a restore drill has passed.
- [ ] Signed evidence exports run on a schedule to a location the database administrator cannot write.
- [ ] The alerts in [deploy/prometheus/alerts.yaml](../../deploy/prometheus/alerts.yaml) are loaded and route to a person.
- [ ] Principal ids are internal ids or keyed hashes, never phone numbers or emails ([integrate.md](integrate.md#choosing-the-principal-id)).
- [ ] At least two instances run, spread across zones.

## Keys

| Key | Create | Retire |
|---|---|---|
| Signing | `consent keys create signing > signing.key` | `consent keys retire <kid>` |
| API, one per system | `consent keys create api --system <id> --scopes capture,check` | `consent keys revoke <key id>` |

Run these with `--db-url` or `CONSENT_DB_URL`. They need database access, which is the admin boundary: there is no key API.

API keys: the key is printed once and only its hash is stored. Give each system its own key with the fewest scopes it needs (`capture`, `check`, `feed`, `read`). A revoked key works for up to 10 seconds more, because each instance caches keys for that long. To rotate, create a new key, deploy it, then revoke the old one.

Signing key: create a new key, switch every instance to the new private key and restart them, then retire the old key. A retired key stays in `GET /v1/jwks` with a `retired_at` time, so exports signed before the retirement keep verifying. Never delete a public key. Output from a run of `keys create signing`, `keys retire` and `GET /v1/jwks`:

```
registered signing key 12c237dca7dab27e
retired 12c237dca7dab27e at 2026-10-08T11:01:07Z
4b406ec53214e915 None
12c237dca7dab27e 2026-10-08T16:31:07.852525+05:30
```

(That run created a spare key and retired it; the full switch-over of the live key was not exercised.)

The private key file must be readable only by the server user (`chmod 600`). Losing it means new documents cannot be signed until you create another key; existing evidence still verifies. Leaking it means someone can forge documents: retire the key at once.

## Backup and recovery

### What needs recovering

| Asset | Where it lives | Back it up by | If lost |
| --- | --- | --- | --- |
| Events, consents, config versions, check log, key metadata | Postgres | Managed point-in-time recovery, or `pg_dump` or physical backups with WAL archiving. Encrypt backups: a backup is a full copy of personal data. | Everything since the last backup. Recover from backup. |
| Signing private key | Your secret store | The secret store's own backup, in a different place from the database backup | New documents cannot be signed under that key id. Create a new key and switch. Old signatures still verify from the JWK set. |
| Public keys (JWKS) | `signing_keys` table | Database backup. Also keep a copy of `GET /v1/jwks` with your exports. | Without them, old exports cannot be verified. |
| API key secrets | Held by each downstream system | Not recoverable by design; only hashes are stored | Create new keys and redeploy them to the systems. |
| Config source | Your version control | Version control | Re-publish. Published versions are in the database. |
| Signed exports | A location the database administrator cannot write | Your object store's versioning | You lose the only defence against a consistent rewrite of a chain ([evidence.md](evidence.md)). |

### Targets

You set them. The server is stateless, so recovery time is the time to restore Postgres, run `consent migrate` and start instances.

- Use a managed or replicated Postgres across zones, with continuous archiving and point-in-time recovery. Recovery point is then seconds to minutes. With nightly dumps only, it is up to a day, and a day of consents and withdrawals can be lost.
- Run at least two instances. If the leader dies another takes over within about 5 seconds.
- Schedule signed exports to a separate location. They are the true disaster copy of the evidence, whatever happens to the database.

### Restore drill

Run this at least every quarter, and after any change to backups. Use a scratch database, never production.

1. Restore the latest backup to a new Postgres.
2. Run `consent migrate` against it, then start one instance with the signing key and `GET /readyz`.
3. Run `consent evidence verify` on a sample of recent exports, with the JWKS you kept.
4. Run `consent checks verify <day>` for a recent closed day.
5. Record the restore time and the age of the newest event you recovered. Those are your measured recovery time and recovery point.

### After a real restore

1. Do the drill steps above before opening traffic.
2. Events after the backup point are gone from the store. Downstream systems that already acted on a withdrawal hold the truth: ask their owners. Re-record those choices through the capture API so the store matches.
3. A system's feed cursor may be ahead of the restored feed. Reset it to the restored head; handlers must tolerate seeing an item twice ([integrate.md](integrate.md)).
4. If the signing key was lost with the database, create a new key and register it. Keep the old public key in the JWK set.

## Monitoring and alerts

`/healthz` says the process is up. `/readyz` says the database is reachable, the config is loaded and the signing key is loaded. Both are on the API port and carry no data.

`/metrics` on the admin listener includes `consent_leader`, `consent_db_pool_*` (see [Database pool](#database-pool)), `consent_feed_lag{system}`, `consent_unacked_stops{system}`, `consent_config_version`, `consent_http_requests_total`, `consent_job_runs_total` and more. [deploy/prometheus/alerts.yaml](../../deploy/prometheus/alerts.yaml) has these rules:

| Alert | Fires when |
|---|---|
| ConsentInstanceNotReady | an instance fails its readiness probe |
| ConsentNoLeader | no instance is leader, so the feed stops advancing |
| ConsentFeedLagGrowing | a system is falling behind the feed |
| ConsentStopsUnacknowledged | a withdrawal has gone unacknowledged for an hour |
| ConsentCheckErrorRate | more than 1% of checks return a 5xx |
| ConsentConfigReloadFailing | an instance cannot reload the config |
| ConsentCheckLatencyHigh | check p99 is above 32 ms for 10 minutes |
| ConsentCheckBudgetBurnFast, ConsentCheckBudgetBurnSlow | the check availability error budget is burning at 14.4x or 6x |

Tune the stop window to your own commitment to people. The console Systems screen shows the same signals per system.

## Suggested SLOs

You choose the numbers. These are a starting point, measured over 30 days.

| SLO | Target | How to measure |
| --- | --- | --- |
| Check availability | 99.9% of check requests are not 5xx | `consent_http_requests_total{route="check"}`; burn-rate alerts below |
| Check latency | 99% of checks answered in under 32 ms at the server | `consent_http_duration_seconds{route="check"}`; the design target on a healthy same-zone Postgres is p99 under 10 ms, and 32 ms leaves room for the histogram buckets and noise |
| Stop acknowledgement | Every stop event is acknowledged within the window you promise people (for example 1 hour) | `consent_unacked_stops` |

The rules file has two groups. `consent` holds the symptom alerts. `consent-slo` records the check error ratio over 5 minutes, 30 minutes, 1 hour and 6 hours, and alerts on error-budget burn: a page at 14.4 times the budget over 1 hour (and 5 minutes), a ticket at 6 times over 6 hours (and 30 minutes). The budget is 0.001 for a 99.9% target; edit the number to match yours.

## Failure behaviour

If Postgres is down, captures and checks return 503. The server never answers a check from a cache and never answers without logging the check. If the leader dies, another instance takes over within about 5 seconds and the jobs resume from state kept in the database. The signing key missing stops the process from starting.

## Upgrades

- Migrations are numbered SQL files embedded in the binary. They only go forward. Run `consent migrate` before starting the new version; the Helm chart does this as a hook.
- `consent serve` refuses to start against a schema newer than it knows.
- Roll instances one at a time. The API under `/v1` is frozen from 1.0: only additive fields.
- Evidence documents carry `schema: consent-evidence/1`. A verifier for version 1 must verify every event ever written, so old exports keep working.
- Back up before each upgrade.

Releases are tags `v*`; the workflow attaches binaries for linux and darwin on amd64 and arm64 with `SHA256SUMS`. Verify the checksum and signature before you run one: see [Verify a release](../../deploy/README.md#verify-a-release).

## Capacity

The design target is 100M people and 20,000 checks a second. It is a design target, not a measured result. Measured numbers, with the hardware and the data size they came from, are in `backend/bench/README.md`.
