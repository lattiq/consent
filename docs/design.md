# Engineering design: Consent Lifecycle Manager v1

**Audience:** engineers building, reviewing or operating the server.  
**Scope:** how version 1 is built: components, data, rules, failure modes. It does not restate the requirements or the API contract ([api/openapi.yaml](../api/openapi.yaml)).

Status: describes version 0.1.0. Requirement IDs in brackets, such as [CAP-1], are listed in [requirements.md](requirements.md). Decisions and their reasons are in [adr](adr).

## 1. Goals and non-goals

Goals

- One binary, one Postgres, one fiduciary. Stateless instances behind any load balancer. [Developer: Setup]
- Capture, store, check, change, renew and withdraw consent through one versioned HTTP API. [CAP-6, USE-1, MAN-2, WDR-1]
- Append-only, per-principal hash-chained events; every artefact and export signed. Tampering relative to an earlier signed artefact or export is detectable offline. [STO-4, STO-8]
- Checks correct at the instant of the response: a withdrawal recorded by any instance is never answered as valid by any instance afterwards. [USE rules]
- 100M+ principals; single check p99 under 10 ms on a healthy Postgres in the same zone. [Developer: scale]
- Configuration (purposes, notices, systems, policy) is files the fiduciary owns, validated, published as immutable versions. [DEF-7, DEF-8]
- No names, contact details or document numbers. Principal ids, guardian ids, operator subjects, verification references and custom fields are pseudonymous identifiers and references; under the DPDP Act they are personal data whenever the fiduciary can link them to a person. Erasing the link is the fiduciary's responsibility and happens in the fiduciary's own systems. [STO rules]

Non-goals (v1)

- Webhooks or any outbound delivery. Downstream systems pull a feed; the fiduciary's own sender delivers messages.
- Identity, age or guardian verification. The fiduciary verifies and records a reference. [CAP-4]
- Retention, erasure, grievances, breach workflows. Out of scope for this version.
- Multi-tenancy. One install serves one fiduciary.
- Consent Manager (Rule 4) registration features.

## 2. Concepts

| Concept | Definition | Requirements |
| --- | --- | --- |
| Principal | The person, identified only by a fiduciary-supplied string `[A-Za-z0-9._:@-]{1,128}`. Carries one flag, `child_or_ward`, and one hash chain. | STO rules, CAP-4 |
| Purpose | Unit of consent. Versioned. Fields: data items, legal basis, validity, mandatory, child-barred, continues-after-withdrawal, mapped systems, status. | DEF-1 to DEF-4, DEF-6, DEF-9 |
| Data item | Catalogue entry a purpose draws on; label per language. | DEF-1, DEF-5 |
| System | A downstream consumer or submitter. Holds API keys. Mapped to purposes. | DEF-6, STO-2 |
| Notice | Text a person reads before choosing. Versioned. Covers a set of purposes at fixed purpose versions. Text per language is a file; its rendered hash is frozen at publish. | DEF-5, DEF-7, CAP-1, STO-7 |
| Policy | Seven settings that loosen DPDPA defaults. Part of config. | [requirements.md](requirements.md) |
| Config version | Immutable snapshot of fiduciary, policy, data items, systems, purposes, notices, rendered notice and message texts and their hashes. Integer, monotonic. | DEF-7, STO-5 |
| Event | Append-only record on a principal's chain. Types: `given`, `declined`, `changed`, `renewed`, `withdrawn`, `expired`, `superseded`, `imported`, `notice_sent`, `message`, `config_published`, `checks_digest`. | STO-1, STO-5, CAP-7 |
| Consent | Projection: the latest state-bearing event per (principal, purpose). The only row the check path reads. | USE-1 |
| Artefact | A principal's full current state across purposes, derived from consents and config at read time, signed. | STO preamble, MAN-1 |
| Check | A read of validity by a system. Logged, not chained; anchored daily by a `checks_digest` event. | USE-1, STO-5 |
| Feed | Global, gap-free, monotonic sequence over events. Read by systems with a cursor. | WDR-6, Downstream: Sync |

Nothing else is a first-class concept. Channels and methods are labels. Operators are actor ids and `recorded_by` subjects inside events.

## 3. Components

```mermaid
flowchart LR
  subgraph clients
    APP[Fiduciary apps and screens]
    SYS[Downstream systems]
    CLI[consent CLI]
    CON[Compliance console]
  end
  subgraph instance["consent (N stateless instances)"]
    API[HTTP API /v1]
    ENG[engine: state, checks, capture rules]
    CFG[config cache + key cache]
    JOBS[jobs on leader: sequencer, expiry, grace, reminders, digest, stats, purge, partitions]
  end
  PG[(Postgres 16+)]
  APP --> API
  SYS --> API
  CLI --> API
  CON --> API
  API --> ENG --> PG
  ENG --> CFG
  PG -. LISTEN/NOTIFY .-> CFG
  JOBS --> PG
```

One process runs the API and, if it holds the leader lock, the jobs. There is no queue, no cache server, no second datastore.

### 3.1 Services

| Service | Role | Runs where | Holds |
| --- | --- | --- | --- |
| Server (`consent serve`) | HTTP API, engine, auth, metrics | N identical instances behind a load balancer | In-memory config and API-key caches only. No consent state. |
| Jobs | Sequencer, expiry, grace, reminders, digest, stats, purge, partitions | Inside the instance that holds the leader lock | Nothing; state is in Postgres |
| CLI (`consent`) | Config validate and publish, evidence export and verify, checks verify, key management, migrate | An operator machine or a CI job | Nothing. Key commands need database access. |
| Web components (`frontend/web/`) | `consent-notice`, `consent-manage`, `consent-banner` custom elements | The fiduciary's own pages in a browser | No token, no key. They talk to the fiduciary's backend. |
| Console (`frontend/console/`) | Staff screens: stats, systems, listings, artefacts, evidence | A static site in a staff browser | A staff token in `sessionStorage` for the tab |
| SDKs (`sdk/`) | Go, Python, TypeScript and Java clients, and offline evidence verification | Inside the fiduciary's backends and downstream systems | An API key supplied by the caller |
| Postgres 16+ | System of record | Managed or self-run, one primary, optional replica | All durable state |

### 3.2 Deployment topology

```mermaid
flowchart LR
  subgraph fid["Fiduciary network"]
    APP["Fiduciary backend and screens"]
    SYS["Downstream systems"]
    STAFF["Staff browser: console and CLI"]
    GW["Gateway: TLS, rate limit"]
    subgraph svc["consent (N stateless instances)"]
      A1["Instance 1 (leader)"]
      A2["Instance 2"]
    end
    PG[("Postgres primary")]
    RO[("Replica, optional")]
    KEY["Signing key: secret store, mounted file"]
    PROM["Prometheus"]
  end
  IDP["OIDC identity provider"]
  APP --> GW
  SYS --> GW
  STAFF --> GW
  GW --> A1
  GW --> A2
  A1 --> PG
  A2 --> PG
  PG -. replication .-> RO
  A1 -. stats, digest .-> RO
  KEY --> A1
  KEY --> A2
  A1 -. JWKS fetch .-> IDP
  A2 -. JWKS fetch .-> IDP
  PROM -- scrape admin port --> A1
  PROM -- scrape admin port --> A2
  SYS -- pull feed, send acks --> GW
```

The only outbound calls from an instance are to Postgres and, if staff tokens are enabled, to the identity provider's discovery and JWKS endpoints. Downstream systems pull the feed; nothing is pushed to them.

### 3.3 Data ownership

| Data | Owner (writes it) | Stored in | Read by |
| --- | --- | --- | --- |
| Config source (YAML, notice and message templates) | Fiduciary, in version control | Files on an operator machine | CLI |
| Published config versions, rendered texts and hashes | Server, on `POST /v1/config/versions` | `config_versions` | Engine (cached), API |
| Events and the chain heads | Engine, in the capture transaction; jobs for expiry, supersession, reminders | `events`, `principals` | Engine, evidence export |
| Consent projection | Engine and jobs | `consents` | Check path, artefact |
| Check log and daily digest | Engine (log); digest job (anchor) | `checks`, then a `checks_digest` event | Staff, evidence export |
| Feed, pending acks, cursors | Sequencer job; systems post acks | `unsequenced`, `feed`, `pending_acks`, `acks`, `feed_cursors` | Downstream systems, stats |
| API key hashes, signing public keys | CLI, against the database | `api_keys`, `signing_keys` | Auth middleware, `GET /v1/jwks` |
| Signing private key | Fiduciary's secret store | A file or environment variable on each instance | Signer, in memory |
| Idempotency records | Engine | `idempotency` | Engine, purged after 24 h |
| Stats snapshots | Stats job | `stats` | Console, API |
| Identity of the person, contact details | Fiduciary's systems; never this product | Not stored | Not applicable |

## 4. Data model

Principal ids are non-empty. The empty id `''` is reserved for the fiduciary's own chain, which holds `config_published` and `checks_digest` events. Timestamps are `timestamptz`, serialised as RFC 3339 with offset.

```sql
CREATE TABLE schema_migrations (
  version    int PRIMARY KEY,
  applied_at timestamptz NOT NULL DEFAULT now(),
  partitions int NOT NULL                     -- hash partition count fixed at install (64)
);

CREATE TABLE principals (
  id            text PRIMARY KEY CHECK (id = '' OR id ~ '^[A-Za-z0-9._:@-]{1,128}$'),
  child_or_ward boolean NOT NULL DEFAULT false,
  lang          text,                       -- language of the last notice shown; used for messages without a notice
  n             bigint NOT NULL DEFAULT 0,  -- events on this chain
  head          bytea                       -- sha256 of the last event document
) PARTITION BY HASH (id);
-- 64 partitions: principals_00 .. principals_63

CREATE TABLE events (                       -- append-only: the app role has INSERT and SELECT only
  id             uuid PRIMARY KEY,                  -- UUIDv7, time-ordered
  principal_id   text NOT NULL,
  n              bigint NOT NULL,                   -- 1-based position on the principal's chain
  type           text NOT NULL,
  at             timestamptz NOT NULL,
  purpose_id     text,                              -- consent, expired and superseded events only; NULL otherwise
  doc            jsonb NOT NULL,                    -- the complete hashed document (§5)
  hash           bytea NOT NULL,                    -- sha256(JCS(doc))
  UNIQUE (principal_id, n)
);

CREATE TABLE unsequenced (                  -- queue: written in the capture transaction, drained by the sequencer
  event_id uuid PRIMARY KEY,
  at       timestamptz NOT NULL
);
CREATE INDEX unsequenced_order ON unsequenced (at, event_id);  -- the sequencer reads the queue in this order

CREATE TABLE feed (                         -- insert-only: one row per event, in commit order
  seq        bigint PRIMARY KEY,
  event_id   uuid NOT NULL UNIQUE,
  purpose_id text,                          -- as on events; NULL for message events so they reach only to_system
  type       text NOT NULL,
  to_system  text,                          -- message events only
  at         timestamptz NOT NULL
);
CREATE INDEX feed_purpose   ON feed (purpose_id, seq) WHERE purpose_id IS NOT NULL;
CREATE INDEX feed_to_system ON feed (to_system, seq) WHERE to_system IS NOT NULL;
CREATE INDEX feed_config    ON feed (seq) WHERE type = 'config_published';

CREATE TABLE consents (
  principal_id    text NOT NULL,
  purpose_id      text NOT NULL,
  base            text NOT NULL CHECK (base IN ('given','declined','withdrawn','expired','superseded')),
  purpose_version int NOT NULL,
  event_id        uuid NOT NULL,                    -- the event that set this row
  at              timestamptz NOT NULL,             -- when base was set
  since           timestamptz,                      -- consent start; original_at for imports
  expires_at      timestamptz,                      -- since + validity; NULL for until-withdrawn
  reask_after     timestamptz,                      -- set with base = 'declined' from the policy then in force
  grace_ends      timestamptz,                      -- set by the grace job at supersession from the policy then in force
  notice_id       text, notice_version int, notice_lang text,
  stale_notice    boolean NOT NULL DEFAULT false,   -- captured against an old notice version
  notice_pending  boolean NOT NULL DEFAULT false,   -- imported, s.5(2) notice not yet sent
  reminded_at     timestamptz,
  channel         text NOT NULL,
  PRIMARY KEY (principal_id, purpose_id)
) PARTITION BY HASH (principal_id);
-- 64 partitions
CREATE INDEX consents_expiry   ON consents (expires_at) WHERE base = 'given';
CREATE INDEX consents_grace    ON consents (grace_ends) WHERE base = 'given';
CREATE INDEX consents_version  ON consents (purpose_id, purpose_version) WHERE base = 'given' AND grace_ends IS NULL;
CREATE INDEX consents_pending  ON consents (purpose_id) WHERE notice_pending;

CREATE TABLE checks (
  at           timestamptz NOT NULL,
  system_id    text NOT NULL,
  principal_id text NOT NULL,
  purpose_id   text NOT NULL,
  valid        boolean NOT NULL,
  reason       text                                 -- NULL when valid
) PARTITION BY RANGE (at);
-- monthly partitions checks_YYYY_MM, each PARTITION BY HASH (principal_id) into 16 leaves checks_YYYY_MM_00 .. _15,
-- created one month ahead by the partitions job; dropped by the fiduciary per its retention
CREATE INDEX checks_principal ON checks (principal_id, at);   -- declared once, built per leaf
CREATE INDEX checks_at        ON checks USING brin (at);       -- bounds the digest job's day scan

CREATE TABLE pending_acks (                 -- stop events awaiting an ack, one row per mapped system
  system_id text NOT NULL,
  event_id  uuid NOT NULL,
  seq       bigint NOT NULL,
  at        timestamptz NOT NULL,
  PRIMARY KEY (system_id, event_id)
);
CREATE INDEX pending_acks_age ON pending_acks (system_id, at);

CREATE TABLE acks (
  system_id text NOT NULL,
  event_id  uuid NOT NULL,
  at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (system_id, event_id)
);

CREATE TABLE feed_cursors (                 -- last seq served to each system
  system_id text PRIMARY KEY,
  cursor    bigint NOT NULL,
  at        timestamptz NOT NULL
);

CREATE TABLE config_versions (
  version      int PRIMARY KEY,
  hash         bytea NOT NULL,          -- sha256(JCS(bundle))
  bundle       jsonb NOT NULL,          -- config + rendered notices and messages (§9)
  published_at timestamptz NOT NULL DEFAULT now(),
  published_by text NOT NULL,           -- OIDC subject
  event_id     uuid NOT NULL            -- the config_published event on chain ''
);

CREATE TABLE api_keys (
  id         text PRIMARY KEY,          -- public prefix
  system_id  text NOT NULL,
  secret     bytea NOT NULL,            -- sha256 of the secret part
  scopes     text[] NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz
);

CREATE TABLE signing_keys (
  kid        text PRIMARY KEY,
  public_key bytea NOT NULL,            -- Ed25519, 32 bytes
  created_at timestamptz NOT NULL DEFAULT now(),
  retired_at timestamptz                -- a retired key verifies only documents dated before retirement (§11)
);

CREATE TABLE idempotency (
  scope        text NOT NULL,           -- system id or OIDC subject
  key          text NOT NULL,
  request_hash bytea NOT NULL,
  status       int,                     -- NULL while the request is in flight
  response     jsonb,                   -- NULL while the request is in flight
  at           timestamptz NOT NULL DEFAULT now(),   -- an in-flight row older than 60 s is abandoned and reclaimed by the next Begin (§7)
  PRIMARY KEY (scope, key)
);
CREATE INDEX idempotency_age ON idempotency (at);

CREATE TABLE stats (
  as_of timestamptz PRIMARY KEY,
  body  jsonb NOT NULL
);
```

Why each table: `principals` holds the chain head and the two per-person facts the engine needs [CAP-4, MAN-4]. `events` is the evidence [STO-1, STO-4]. `unsequenced` and `feed` give the feed its commit-ordered number without ever updating `events` [ADR-0002]. `consents` is the check-path projection [USE-1]. `checks` records every validity read [STO-5, Prove]. `pending_acks` and `acks` answer "which systems have not acted" without scanning stops [WDR-6]. `feed_cursors` records how far each system has read; it is kept in the database rather than in memory because lag is a compliance signal that must survive restarts and leader changes and be visible from every instance [Monitor]. `config_versions` keeps every version forever [DEF-7]. `api_keys` and `signing_keys` are auth and evidence infrastructure. `idempotency` makes writes safe to retry. `GET /v1/principals` lists over `consents`, so it covers principals with a row; `never_asked` is not listable (state to predicate table in §6). `stats` is a snapshot for the compliance owner [Monitor]. `schema_migrations` records the schema version and the partition count the install was created with.

Roles. `consent migrate` runs as the schema owner and takes `--app-role <name>` (default `consent_app`), the role `serve` connects as. The migration grants `SELECT, INSERT` on `events` and `feed` to the app role and revokes `UPDATE, DELETE, TRUNCATE`; the application cannot alter evidence even through a bug. Every other table gets `SELECT, INSERT, UPDATE, DELETE`.

No foreign keys. Partitioned tables cannot be FK targets without the partition key in every reference, and the engine never writes a `consents` or `events` row outside the transaction that creates its principal.

## 5. Event schema

An event is a JSON document. The stored `doc` is exactly what is hashed; columns are copies for indexing. Fields present on every event:

| Field | Type | Meaning |
| --- | --- | --- |
| `id` | string | UUIDv7 |
| `type` | string | one of the twelve types in §2 |
| `at` | string | server time, RFC 3339 |
| `principal` | string | chain owner; `""` for the fiduciary chain |
| `n` | integer | position on the chain, from 1 |
| `prev` | string or null | `sha256:<hex>` of event n-1; null when n = 1 |
| `config_version` | integer | config current when the event was written |
| `system` | string | submitting system id; `"consent"` for job-written events |

Consent events (`given`, `declined`, `changed`, `renewed`, `withdrawn`, `imported`) add [STO-2, STO-6, CAP-2, CAP-4, CAP-7]:

| Field | Type | Notes |
| --- | --- | --- |
| `purpose`, `purpose_version` | string, integer | version taken from the notice version's snapshot, or current when no notice |
| `choice` | string | `accept` or `decline` |
| `notice` | object | `{id, version, language, hash, privacy_policy_hash?}`; required for `accept` unless imported; omitted when absent |
| `channel` | string | label from config |
| `method` | string | `screen`, `read_aloud`, `api`, `import` |
| `actor` | object | `{type: principal|guardian|operator, id}`; guardian adds `verification: {method, place, reference}` |
| `recorded_by` | object | `{subject}`: the staff member who submitted the capture, from the OIDC token subject, or supplied by a branch app on a system key; omitted when no staff member was involved |
| `child_or_ward` | boolean | as recorded at this event |
| `preselected` | boolean | the choice was pre-ticked; with `choice` this shows whether the person changed it |
| `stale_notice` | boolean | notice version was not current at capture |
| `import` | object | `{source, original_at}` for `imported`; omitted otherwise |
| `custom` | object | fiduciary fields [STO-3]; values are strings, integers, booleans, null, or nests of those; no floats; omitted when empty |

Optional objects are omitted, never `null`: a document never carries `"notice": null`, `"import": null`, `"recorded_by": null` or `"custom": {}`. Go types use `omitempty`; the OpenAPI schema marks them optional. This keeps the hashed form free of a choice between null and absent.

`expired` and `superseded` carry `purpose`, `purpose_version` and (for superseded) `grace_ends`. `notice_sent` carries `notice: {id, version, language, hash}`, `channel`, `actor` and optional `recorded_by: {subject}` under the §13 rules (set from the OIDC subject; a system key may supply it). `message` carries `template`, `language`, `to_system`, `purpose`, `event` (id of the event it acknowledges; absent for reminders), `text`. `config_published` carries `version`, `hash`, `by`. `checks_digest` carries `day` (UTC date `YYYY-MM-DD`), `partition` (the monthly parent `checks_YYYY_MM` holding the rows), `count` and `hash` (§11).

Hash: `hash = sha256(JCS(doc))` where JCS is RFC 8785 over the document above (the `hash` itself is not inside the document; the feed `seq` is not inside, since it is assigned after commit and is not evidence). Values are strings, integers, booleans and null only; integers are bounded to the range `[-(2^53 - 1), 2^53 - 1]` so every RFC 8785 implementation, including those built on IEEE 754 doubles, serialises them identically. Larger integers and floats are refused at capture (`custom_value_type`). This keeps JCS number serialisation trivial and makes the canonical form reproducible from `jsonb`, which does not preserve float text.

Event types are derived by the engine from the prior state and the choice; clients never name them [ADR-0005]:

| prior state | `accept` | `decline` |
| --- | --- | --- |
| never asked | `given` | `declined` |
| declined | `given` (after re-ask wait) | `declined` |
| withdrawn | `given` | `declined` |
| active, duration validity | `renewed` | `withdrawn` |
| active, until withdrawn | `changed` | `withdrawn` |
| superseded | `given` | `declined` |
| expired | `renewed` | `declined` |

A capture with `import` records `imported` regardless of prior state.

## 6. State derivation

Stored `base` is coarse; the visible state is computed on every read from `base`, config and the clock. Nothing is rewritten when config is published [MAN-3, ADR-0001].

```
state(row, purpose, now):
  none                      -> never_asked
  base declined             -> declined   (reask_after as stored on the row)
  base withdrawn            -> withdrawn
  base expired              -> expired
  base superseded           -> superseded (grace_ends stored; valid while now < grace_ends)
  base given:
    expires_at <= now       -> expired
    grace_ends != nil       -> superseded, grace_ends as stored (valid while now < grace_ends)
    s = supersededAt(purpose, purpose_version)   # earliest published_at of a purpose version > purpose_version with needs_reconsent
    s != nil                -> superseded, grace_ends = s + policy.superseded_grace_days
    else                    -> active
```

`supersededAt` is a lookup in the in-memory config history: per purpose, the list of `(version, needs_reconsent, published_at)`. It is tiny and never touches the database. Windows are pinned on the row when they are set: `reask_after` at the decline, `grace_ends` by the grace job within a minute of the supersession, each from the policy in force at that moment, so a later policy change applies to windows that start after it and never moves one already running. The third `base given` branch covers the minute before the grace job has stamped the row; the expiry and grace jobs later write `base = expired|superseded` and append the matching event, so the stored and derived answers converge, and the derived answer is authoritative in between.

Validity for a system [USE-1 to USE-4, DEF-3, DEF-9]:

```
check(principal, purpose, system):
  purpose unknown                                    -> 400 problem (caller bug)
  policy.mapped_systems_only and system not mapped   -> not valid, not_mapped
  purpose retired                                    -> not valid, purpose_retired
  principal.child_or_ward and purpose.child_barred   -> not valid, child_barred
  purpose.legal_basis == legitimate_use              -> valid, basis legitimate_use
  state active                                       -> valid, basis consent, until expires_at
  state superseded and now < grace_ends              -> valid, basis consent, until grace_ends
  state withdrawn and purpose.continues_after_withdrawal -> valid, basis law
  otherwise                                          -> not valid, reason = state
```

Reasons: `never_asked`, `declined`, `withdrawn`, `expired`, `superseded`, `child_barred`, `purpose_retired`, `not_mapped` [USE-2].

Listing by state [MAN-5, CAP-7]. `GET /v1/principals?purpose=&state=` filters by visible state, not stored `base`. The store maps each state to a predicate over `consents`; the version test uses `superseded_below`, the lowest purpose version with no later `needs_reconsent` version, which the engine takes from the config history and passes in the filter:

| `state` | Predicate |
| --- | --- |
| `active` | `base = given AND (expires_at IS NULL OR expires_at > now) AND grace_ends IS NULL AND purpose_version >= superseded_below` |
| `superseded` | `base = superseded OR (base = given AND grace_ends IS NOT NULL AND (expires_at IS NULL OR expires_at > now))` |
| `expired` | `base = expired OR (base = given AND expires_at <= now)` |
| `declined` | `base = declined` |
| `withdrawn` | `base = withdrawn` |
| `never_asked` | not listable: the listing covers principals with a row |

A `given` row whose supersession the grace job has not yet stamped (the third `base given` branch above) is listed as `active` for up to a minute; the artefact and check already say `superseded`. The table agrees with the derivation in every other case, including expiry winning over a stamped grace window.

## 7. Check path and consistency

Request: one system, up to 1000 principals, up to 50 purposes. Path per request:

1. Resolve key from the in-process key cache (hit) or `api_keys` (miss, then cached).
2. Validate purposes against the cached current config.
3. One `REPEATABLE READ` read-only transaction on the primary with one pgx batch: `SELECT id, child_or_ward FROM principals WHERE id = ANY($1)` and `SELECT ... FROM consents WHERE principal_id = ANY($1) AND purpose_id = ANY($2)`. The isolation level makes the two reads one snapshot, so a capture committing between them cannot produce a flag from before and a row from after.
4. Compute results in memory.
5. One multi-row `INSERT INTO checks`, autocommitted. The response is sent only after this commits, so a served answer is always logged [STO-5].

Budget for a single principal and purpose: two primary-key lookups and one insert, each under 1 ms on a warm database in the same zone; 2 to 4 ms end to end, p99 under 10 ms. The key and config caches are the only caches. Consent state is never cached, and check reads always go to the primary, so a withdrawal committed by instance A is visible to a check on instance B in the next statement [USE rules, ADR-0004]. Replicas may serve stats, listings and exports; they never serve checks or artefacts.

Capture is one transaction, preceded by one autocommitted statement when the request carries `Idempotency-Key`:

0. `Begin`: `INSERT INTO idempotency (scope, key, request_hash) ... ON CONFLICT (scope, key) DO UPDATE SET request_hash, status = NULL, response = NULL, at = now() WHERE idempotency.status IS NULL AND idempotency.at < now() - interval '60 seconds' RETURNING ...`, autocommitted. A new key inserts an in-flight row; an in-flight row older than 60 s is treated as abandoned and taken over; a finished row with the same `request_hash` replays the stored response; a different hash is 422 `idempotency_mismatch`; a younger in-flight row is 409 `in_progress` at once, so a concurrent duplicate never waits and never runs [§22.20].
1. `INSERT INTO principals (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET id = excluded.id RETURNING id, child_or_ward, lang, n, head`. One statement creates the row if absent and locks it either way, so two first captures for a new principal cannot both believe the chain is empty.
2. `SELECT ... FROM consents WHERE principal_id = $1` for the prior rows.
3. The engine applies the capture rules below, computes events (chain position, `prev`, hash), the new rows and the response body.
4. `INSERT INTO events`, `INSERT INTO unsequenced`, `INSERT ... ON CONFLICT DO UPDATE` on `consents`, `UPDATE principals SET n, head, child_or_ward, lang`, and `UPDATE idempotency SET status, response` on the in-flight row. Commit.

The finished idempotency row is part of the capture transaction (`WriteSet.Idempotency`), so the events and the stored response commit in one atomic step: there is no moment at which the events exist but a retry would re-run them, or the response exists without its events. A refusal or a failed transaction deletes the in-flight row (`Abandon`) so a retry can run. The store keeps a separate `Finish` only for `POST /v1/feed/acks`, the one idempotent write that does not go through `Append`; it has no chain to commit with. Two captures for the same principal never interleave; captures for different principals never contend. A capture is all or nothing: if any choice is refused the whole request fails with a problem listing each refusal.

Capture rules, in order. The first two are request-level and carry no `purpose` in the problem's `errors[]`; the rest are per purpose [CAP-2 to CAP-4, DEF-4, DEF-9, §22]:

| Rule | Refusal |
| --- | --- |
| `actor.type = principal` and the principal is a child or ward (stored flag, or `child_or_ward: true` in the request) | `guardian_required` |
| `actor.type = guardian` and `child_or_ward` is not `true` in the request | `guardian_required` |
| `preselected: true` where policy forbids it | `preselection_not_allowed` |
| purpose retired | `purpose_retired` |
| `accept` of a child-barred purpose when the principal is a child or ward, by any actor | `child_barred` |
| `accept` of a declined purpose before `reask_after` by any actor but the principal | `reask_too_soon` |
| notice version not current and the pinned purpose version has a later version with `needs_reconsent` | `notice_not_current` (regardless of `old_notice_capture`) |
| notice version not current, no such later version, `old_notice_capture = refuse` | `notice_not_current` |

With `old_notice_capture = accept_and_flag` and no re-consent version in between, the capture is recorded with `stale_notice = true`. A principal actor is refused on any flagged principal and a guardian actor must send `child_or_ward: true`, so `child_or_ward` goes from true to false only through an operator.

## 8. Change feed and acknowledgements

The feed is the `feed` table in `seq` order. `events` is never updated: the capture transaction inserts the event and a row in `unsequenced`; every 250 ms the leader's sequencer drains that queue, 1000 rows per transaction and repeating until a batch is short or 200 ms have passed, so a burst does not wait many ticks. Each transaction inserts `feed` rows numbered `max(seq) + 1 ..` in `(at, event_id)` order, inserts a `pending_acks` row for every stop event per system mapped to its purpose in the current config, and deletes the queue rows. A reader that remembers the last `seq` it saw never misses an event committed later with a lower number, because numbers are assigned only to committed rows [ADR-0002]. Feed latency is bounded by that tick plus commit latency; it is not on the check path.

A system reads `GET /v1/feed?cursor=<seq>&limit=` and receives events where any of: `purpose_id` is in the purposes it is mapped to in the current config; `type = config_published`; `type = message` and `to_system` is the caller. The read is one query over `feed` bounded to the window `cursor < seq <= cursor + 100000`, joined to `events` for the documents, so a filtered read never scans more than 100,000 sequence numbers however sparse the system's purposes are; `feed_purpose`, `feed_to_system` and `feed_config` make it an index range per predicate. The response carries `next_cursor` and `head`:

- `next_cursor` is the `seq` of the last item when the page is full (`items` has `limit` entries), else `min(head, cursor + 100000)`. It is never null: a system whose purposes are quiet advances through the window and catches up at one request per 100,000 events.
- `head` is the highest `seq` assigned.

The cursor is transparent on purpose: systems persist it. Each entry has `ack_required: true` for `withdrawn`, `expired` and `superseded` on the system's purposes [WDR-6, Downstream: Acknowledge]. Every read updates `feed_cursors` for the caller.

`POST /v1/feed/acks` records `(system, event_id)` in `acks` and deletes the matching `pending_acks` rows; idempotent, an already acknowledged id counts as acknowledged. Ids that are neither pending nor acknowledged for the caller are returned in `rejected`. `GET /v1/systems` shows, per system: `cursor`, `lag` (`head - cursor`) and `unacknowledged` (`total`, `overdue` older than the `overdue` query parameter, default `PT1H`, and `oldest_at`), each read index-only from `pending_acks_age`. The compliance owner sees who has not acted [WDR-6, Monitor]. Systems that have missed a window catch up from any cursor; nothing is ever deleted from `events` or `feed` [Downstream: Sync].

## 9. Config lifecycle

Source: a YAML or JSON file the fiduciary owns, validated by `backend/schema/config.schema.json` and the Go validator, plus notice files under `backend/content/notices/<lang>/<template>.md`. `consent config validate <file>` runs offline. `consent config publish <file>` renders every notice and message in every language, builds the bundle, and `POST /v1/config/versions` with `previous_version` set for optimistic concurrency. The server re-validates, assigns `version = previous_version + 1`, stores the bundle, appends `config_published` on chain `''`, commits, and `NOTIFY config` so every instance reloads [DEF-7, STO-5, Change]. A bundle whose hash equals the version in force is not published: the server returns that version with 200 instead of 201, which also makes a retried publish safe.

Bundle = `{config, notices: {<id>: {<version>: {<lang>: {text, hash, privacy_policy_hash?}}}}, messages: {<lang>: {<template>: {<purpose>: text}}}}`. `hash = sha256(JCS(bundle))`. Versions are immutable: the bundle is stored once and never updated. Clients read a version with `GET /v1/config/versions/{version}`; `current` is an alias for the version in force.

Declared versions. `purposes[].version` and `notices[].version` are written by the author. The validator compares with the previous published version and refuses the publish unless:

- a purpose whose data items, legal basis, clause, mandatory, validity, child_barred or continues_after_withdrawal changed has a higher version; `needs_reconsent` is required to be true when data items, legal basis or clause changed [DEF-8];
- a purpose whose fields are unchanged keeps its version;
- a notice whose rendered text in any language, purpose list, purpose versions, verification methods or links changed has a higher version; otherwise keeps its version;
- a retired purpose is never un-retired and keeps its last version [DEF-9];
- a purpose referenced by a notice is live; mapped systems exist; data items exist; languages are from the 23 allowed; validity is `PnY`, `PnM`, `PnD` or null;
- a notice whose template uses `{{verification_method}}` declares `verification_methods` in every language it provides;
- a consent-basis purpose covered by no notice requires `fiduciary.rights_link`, which its messages link to (§14);
- notice checks from `backend/defaults/dpdpa.yaml` pass per language (§10).

Each notice version therefore pins its purposes at fixed versions. A capture against notice `(id, version)` stamps those purpose versions on the events; that is what the person read.

The in-memory config holds every published version (bundles are kilobytes; a fiduciary publishes tens of versions a year). `supersededAt` in §6 reads the per-purpose version history from it.

## 10. Notice rendering and hashing

Templates are the files under `backend/content/notices/<lang>/<template>.md` and `backend/content/messages/<lang>/<template>.txt`. They use a fixed Mustache subset: `{{name}}` variables and one repeated section, `{{#purposes}} ... {{/purposes}}`, rendered once per purpose in notice order. No other sections, no inverted sections, no partials, no escaping. Variable names are snake_case and identical in every language (`backend/content/check.py` enforces this). Templates exist only on the author's machine: the server holds rendered texts and hashes from the bundle and never reads a template [ADR-0006].

Two kinds of placeholder:

| Kind | Placeholders | Resolved |
| --- | --- | --- |
| Publish-time | `fiduciary_name`, `contact_name`, `contact_email`, `notice_version`, `withdraw_link`, `rights_link`, `board_link`, `verification_method` (from `notices[].verification_methods` in the notice's language); inside `{{#purposes}}`: `purpose_name`, `purpose_description`, `data_items` (labels joined by `, `), `mandatory`, `validity` | by `consent config publish`, from config and `backend/content/labels.yaml`; the result is hashed |
| Display-time | `child_name`, `original_consent_date` | by the fiduciary's screen, after fetching the published text; they stay verbatim in the published, hashed text |

`original_consent_date` is provable: the verifier fills it from `import.original_at` of the `imported` events on the same chain when it prints a notice, so the text shown to a person can be reconstructed from evidence alone. `child_name` is not in evidence; the fiduciary holds it. `verification_method` was display-time in the first draft and is now publish-time because a verification method stated by the screen cannot be proved afterwards, while one declared in config is in the hashed text [CAP-4].

`mandatory` and `validity` need words in each language ("Yes", "No, optional", "Until you withdraw", "365 days"). Those live in `backend/content/labels.yaml`, keyed by language: `mandatory`, `optional`, `until_withdrawn`, `days`, `months`, `years` (the last three with `{{n}}`). A placeholder that is neither publish-time nor display-time fails validation; so does a display-time placeholder in a message.

Rendered text is normalised before hashing:

1. UTF-8, no BOM, Unicode NFC. Text that is not valid UTF-8 is rejected, never repaired.
2. `\r\n` and `\r` become `\n`.
3. Trailing spaces and tabs are removed from every line.
4. Trailing blank lines are removed; the text ends with exactly one `\n`.

`hash = "sha256:" + hex(sha256(normalised))`. Markdown is hashed as source; screens render it. The four normalisation steps remove only differences that editors and transports introduce and no reader can see, so a hash mismatch always means different wording. The same function hashes the privacy policy file when a notice references one [STO-7, DEF-5]. A screen that fills display-time placeholders submits the hash of the published text, which `GET /v1/notices/{id}` returns together with `display_placeholders` so the screen knows what to fill [CAP-1].

The same response carries what a screen needs to draw itself, so it needs no attributes for them: `languages` (every language this notice version is published in), `policy: {preselect_optional, explicit_accept_mandatory}` (the policy in force now, so a screen pre-selects nothing it may not), and per purpose `legal_basis` next to `mandatory`, `label`, `description` and `data_items`, so a screen collects a choice only for `consent` purposes. The web components use these values and let their attributes override them.

Notice checks (R.3, from `backend/defaults/dpdpa.yaml`): for each language, the rendered text contains every data item label of every purpose in the notice (R.3(b)(i)), every purpose description (R.3(b)(ii)), the fiduciary contact (s.6(3)), the three links (R.3(c)), and the `mandatory` label per purpose so mandatory and optional are told apart (CAP-3).

Messages: templates `consent_given`, `consent_declined`, `consent_changed`, `consent_renewed`, `withdrawal_effective`, `expiry_reminder`, `reconsent_needed`, with `fiduciary_name`, `purpose_name`, `link` and `expiry_date`. `consent config publish` renders each template per language and purpose, resolving `fiduciary_name`, `purpose_name` and `link` (§14), and stores the result in the bundle; `expiry_date` (`YYYY-MM-DD`; local date formats are the sender's) is the one value the engine substitutes when it writes a `message` event. Instances never read the filesystem.

## 11. Evidence

Chain. Each principal's events form a chain through `prev`; `principals.head` is the latest hash. Verification of a principal: recompute `sha256(JCS(doc))` for each event in `n` order, check `prev` links and that the last equals `head`. A deleted, altered or inserted event breaks the chain; a truncated chain fails the head comparison [STO-4]. Chains are per principal so writes for different principals never serialise [ADR-0003].

Signing. One Ed25519 key per install, generated by `consent keys create signing`; the private key is a file or environment variable, the public key is stored in `signing_keys` and served at `GET /v1/jwks`, where each entry carries `created_at` and, once retired, `retired_at`. Rotation adds a key and retires the old one. Artefacts and exports carry `signature`: a detached compact JWS (RFC 7515, RFC 7797 `b64:false`) with header `{"alg":"EdDSA","kid":...,"b64":false,"crit":["b64"]}` over `JCS(document without signature)`. Verifiers rebuild the payload from the document, so no second copy travels. A verifier accepts a signature only if the document's date (`as_of` for an artefact, `exported_at` for an export) lies within the key's validity: `created_at <= date` and `date < retired_at` when retired. A key that leaks after retirement therefore cannot forge a document dated after the retirement, and the fiduciary's response to a suspected leak is to retire the key with `retired_at` set to the last trusted moment.

Checks digest. Checks are logged, not chained (§22.9); the `checks` table is writable by the app role and droppable by the fiduciary. To make its content tamper-evident, the digest job writes one `checks_digest` event on chain `''` per closed UTC day: `{day, partition, count, hash}` where `day` is the UTC date, `partition` is the monthly parent `checks_YYYY_MM` that holds the day (its 16 hash leaves are an implementation detail of that parent), the day's bounds are `[day 00:00:00Z, day + 1 00:00:00Z)` in UTC, and `hash` is sha256 over the rows of that day ordered by `(at, system_id, principal_id, purpose_id)`, each row encoded as `JCS({at, system, principal, purpose, valid, reason})` followed by `\n`, with `at` serialised as UTC RFC 3339 with microseconds (`2026-09-01T03:30:00.000000Z`) so the digest does not depend on the session time zone or the stored precision. `consent checks verify <day>` recomputes the digest from the database and compares it with the event; an export of chain `''` carries every digest, so a reviewer holding an old export can tell whether a day's checks were altered or dropped after the digest was written. Rows of the current day are not yet anchored; that window is one day plus the job's margin.

Threat model. The chain plus the signature detects tampering relative to an earlier signed artefact or export: an event altered, removed or inserted after a document was signed is caught by comparing the chain in the database with the chain in the document. A writer with database access can rewrite a chain consistently, including `principals.head`, and the next signed artefact will be internally consistent; the signing key signs whatever the engine derives. The defence is periodic exports (and the artefacts clients already receive) held outside the database, which fix the chain head at known times; the digest events do the same for checks. The system makes tampering detectable, not impossible; the fiduciary's database access controls and export schedule set how small the undetectable window is.

Export. `GET /v1/principals/{id}/evidence[?checks=true]` returns:

```
{ "schema": "consent-evidence/1", "exported_at", "fiduciary": {id, name},
  "principal", "chain": {n, head},
  "config_versions": [{version, hash, published_at, policy, purposes}],   // every version any event references
  "notices": [{id, version, language, hash, text, privacy_policy_hash?}],  // every notice any event references
  "events": [ ...docs in n order... ],
  "checks": [ {at, system, purpose, valid, reason} ],       // only with ?checks=true
  "artefact": { ... },                                      // §12, as of exported_at
  "signature": "<detached JWS>" }
```

`config_versions[].policy` is the policy of that version, so the verifier can re-derive `reask_after` and `grace_ends` offline. `POST /v1/evidence/verify` and `consent evidence verify <file> --jwks <file>` run the same checks: signature and key validity, every event hash, chain links, head, every notice text hashes to its claimed hash, and the artefact equals the state derived from the events and config versions in the file. The CLI needs no database [STO-8, Prove].

## 12. Artefact

`GET /v1/principals/{id}` derives the artefact from `principals`, `consents` and config at request time and signs it:

```
{ "schema": "consent-artefact/1", "fiduciary": {id, name}, "principal", "child_or_ward",
  "as_of", "chain": {n, head}, "config_version",
  "purposes": {
    "<id>": { "label", "state", "valid", "basis"?, "reason"?, "until"?, "legal_basis", "purpose_version",
              "notice": {id, version, language, hash, privacy_policy_hash?}?, "since", "expires"?,
              "grace_ends"?, "reask_after"?, "channel", "stale_notice", "notice_pending",
              "continues_after_withdrawal"? } },
  "signature" }
```

`label` is the purpose name in the language of the principal's last notice (`principals.lang`), English when the purpose has no label in it, so a screen can list the purposes without fetching a notice. The verifier replays the language from the chain and compares the label like every other field.

Purposes present: every purpose with a consent row, plus every live legitimate-use purpose. Never-asked consent purposes are absent, as in the PRD sample. `valid`, `basis`, `reason`, `until` follow §6 exactly, so an artefact and a check never disagree [MAN-1, CAP-5, USE-3].

## 13. Auth

Two credential kinds, one middleware.

System API keys. Format `ck_<id>_<secret>`; the server stores `sha256(secret)`. Scopes: `capture`, `check`, `feed`, `read`. A key belongs to one system; `system` in events, checks and acks is taken from the key, never from the body [STO-2, STO-6, DEF-6]. Created and revoked with `consent keys create|revoke` (database access is the admin boundary; no key API in v1).

Staff via OIDC. `auth.oidc: {issuer, audience, roles_claim}` in the server config. Bearer JWTs are verified against the issuer's JWKS. Roles [Developer: control what each person can change]:

| Role | May |
| --- | --- |
| `administrator` | everything below, plus `POST /v1/config/versions` |
| `compliance_owner` | `POST /v1/config/versions`, stats, systems, listings, artefacts, events, checks, evidence, verify |
| `operator` | capture with any `actor.type`; artefacts; notices |
| `auditor` | read everything, evidence, verify; no writes |

Who submitted is always recorded [STO-6]. With a staff token, `recorded_by.subject` on every consent event and every `notice_sent` event is the token subject; a supplied `recorded_by` must equal it or the request fails `recorded_by_mismatch`. When `actor.type = operator`, `actor.id` must also equal the subject. With a system key, the branch app authenticates its staff and supplies `recorded_by: {subject}` for captures a staff member assisted; when `actor.type = operator` and `recorded_by` is absent the engine sets `recorded_by.subject = actor.id`. A capture with no staff involved (the person in the app) carries no `recorded_by`. Every request logs `system` or `subject`.

## 14. Notifications

Delivery is the fiduciary's. The engine writes a `message` event addressed to `messages.system` from config, one per consent event: `given` and `imported` render `consent_given`, `declined` renders `consent_declined`, `changed` renders `consent_changed`, `renewed` renders `consent_renewed`, `withdrawn` renders `withdrawal_effective`; the reminders job renders `expiry_reminder` and `reconsent_needed`. The language is the triggering notice's when the event has one, else `principals.lang`, else `en`; withdrawals, imports and reminders have no notice, so they use `principals.lang`. The `link` in every message for a purpose is the `withdraw` link of the latest notice version that covers the purpose in the config being published, else `fiduciary.rights_link`; it is fixed at publish (§10). The message system reads them on the feed, sends through its SMS, email or WhatsApp provider, and may coalesce several for one person; messages are not stops and need no ack. Messages are chained events, so the export proves an acknowledgement was issued and when [Data principal: Give, Withdraw; Operator: Capture; WDR-3 through the withdrawal text]. If `messages.system` is absent no message events are written.

## 15. Background jobs and leader election

One leader. Each instance holds a dedicated connection and tries `pg_try_advisory_lock(0x434f4e53)` every 5 s; the holder runs the jobs and releases on shutdown; a dropped connection releases the lock. The lock is a scheduler, not a guarantee: a leader whose connection dropped may run one more tick before it notices. Two fences make that harmless. Every job transaction begins with `pg_advisory_xact_lock(0x434f4e54)` (a second key; the leader's session lock lives on another connection and would block the same key), so two leaders' job transactions serialise instead of interleaving. And every change that appends an event goes through `Append`, which re-reads the row under the principal lock, checks `event_id` is still the one the candidate was selected with and re-runs `Derive`; on a mismatch, or if the row no longer qualifies, the job skips it. A renewal that lands between selection and lock is therefore never expired. The one exception is `StampGrace` (grace pass 1): a bulk predicate update that sets `grace_ends` on rows `base = given AND purpose_version < v AND grace_ends IS NULL`, touches no event and no chain head, and is safe without the principal lock because the predicate re-selects the row at update time and a capture that replaces the row in between writes a fresh row the predicate no longer matches. Jobs are idempotent and batch 1000 rows per transaction.

| Job | Interval | Work | Requirements |
| --- | --- | --- | --- |
| sequencer | 250 ms | drain `unsequenced` into `feed` in `(at, event_id)` order, 1000 rows per transaction, repeating until a batch is short or 200 ms have passed; insert `pending_acks` for stop events per mapped system; delete the queue rows | feed, WDR-6 |
| expiry | 1 min | `base = given AND expires_at <= now()`: set `expired`, append `expired` event | MAN-4, STO-1 |
| grace | 1 min | pass 1: for each supersession point `(purpose, v, s)`: rows `base = given AND purpose_version < v AND grace_ends IS NULL`: set `grace_ends = s + policy.superseded_grace_days`. Pass 2: rows `base = given AND grace_ends <= now()`: set `superseded`, append `superseded` event | MAN-3 |
| reminders | 1 h | `base = given AND reminded_at IS NULL` and either `grace_ends` set or `expires_at <= now() + reminder_days`: append `message` (`reconsent_needed` or `expiry_reminder`), set `reminded_at`. One reminder per row; a re-consent or renewal writes a fresh row | MAN-3, MAN-4 |
| digest | 1 h | for the most recent UTC day closed at least one hour ago with no `checks_digest` event: compute `{day, partition, count, hash}` (§11) and append it on chain `''`. Back-fill: look back 90 days from that day and digest the days that have none, oldest first, at most 7 per tick; days with no checks are skipped | STO-5 |
| stats | 1 h | counts per purpose by state and channel, expiring counts, stale and pending counts, unacknowledged stops per system from `pending_acks`; write `stats` row | Monitor, MAN-5, WDR-6 |
| purge | 1 h | delete `idempotency` rows older than 24 h, 1000 per transaction | ops |
| partitions | 1 d | create next month's `checks` partition and its 16 hash leaves | ops |

Each job locks the principal row as capture does, so chains stay consistent. Grace and expiry process rows over minutes, never in the publish transaction. Stats and the digest read a replica when `db.replica_url` is set; the digest's one-hour margin covers replica lag.

## 16. Scale plan

Targets: 100M principals, 5 purposes each, 500M `consents` rows, 1B `events`, 20k checks/s.

- `principals` and `consents` are hash-partitioned 64 ways from the first migration. Point reads are unaffected; vacuum, reindex and future maintenance run per partition. Partition count is fixed at install and recorded in `schema_migrations`.
- `events` is one table and is never updated. 1B rows at about 400 bytes is 400 GB plus two btrees; `feed` adds 1B rows at about 80 bytes with four btrees. This is within one Postgres and stated as such.
- `checks` at 20k/s is 50B rows a month, about 4 TB of heap and 1.5 TB of `checks_principal` btree per month. The monthly range partition bounds what the fiduciary drops per its retention; the 16 hash leaves per month keep each `(principal_id, at)` btree to about 3B entries so random inserts stay in cache and `GET /principals/{id}/checks` touches one leaf per month. Retention is the fiduciary's: at this rate a 90-day retention holds about 12 TB of checks and 150B rows. That is a large Postgres but not a different system. The stated lever beyond it is a separate database for `checks` (the store interface already isolates it; `--db-checks-url` in a later version), and `checks.sample` is deliberately not offered because STO-5 says every check is recorded. The digest job reads a full day (1.7B rows at the ceiling) once; on a replica it is a sequential pass that takes hours at that rate and minutes below 1k/s.
- Hot path reads never scan: `principals` PK, `consents` PK, `api_keys` PK. Config and keys live in memory.
- Instances scale horizontally; the primary's write load is captures (hundreds per second at most), the sequencer's inserts and check logs.
- Stats, listings and exports can read a replica; they tolerate lag and say `as_of`.

Benchmark publishes: single check p50/p99, 100x5 batch p99, capture p99, feed read p99, at 100M principals, with the hardware named.

## 17. Failure modes

| Failure | Behaviour |
| --- | --- |
| Postgres unreachable | checks and captures return 503 problem `storage_unavailable`; never a cached answer |
| Check log insert fails | the check returns 503; no unlogged answer is served |
| Instance dies mid-capture | before commit: the capture transaction rolls back, the autocommitted in-flight `idempotency` row stays; a retry with the same `Idempotency-Key` gets 409 `in_progress` until the row is 60 s old, then `Begin` reclaims it and the retry runs. After commit: the events and the stored response committed together, so the retry replays the stored response and nothing runs twice |
| Two requests with one `Idempotency-Key` in flight | the second gets 409 `in_progress` immediately and retries after the first completes; it never executes the write twice |
| Leader dies | another instance acquires the lock within 5 s; jobs resume from state in rows, nothing is lost; feed assignment pauses, cursors stay valid |
| Leader's lock connection drops unnoticed | the next leader's job transactions serialise with the old one's through the transaction fence; row re-checks under the principal lock make a duplicate run a no-op |
| Config notify missed | instances also poll `config_versions` every 30 s |
| Two publishes race | `previous_version` mismatch returns 409 |
| Clock skew between instances | `at` is server time per instance; `n` orders chains, `seq` orders the feed; derived expiry uses the responding instance's clock, so skew bounds the window of disagreement |
| Signing key missing | the process refuses to start |
| Notice hash submitted that was never published | 422 `notice_unknown`; the capture is refused rather than recorded against unknown text |

## 18. Observability

`GET /healthz` (process up) and `GET /readyz` (database reachable, config loaded, signing key loaded, not shutting down) are served on the API listener without auth; they carry no data. So is `GET /openapi.yaml`, the contract of the running version. With `--docs` the API listener also serves an interactive reference at `/docs`; it is off by default because the page loads a script from a CDN.

All three signals use OpenTelemetry ([ADR 0013](adr/0013-opentelemetry-metrics.md)), with one resource on each: `service.name` (`consent`, or `OTEL_SERVICE_NAME`), `service.version`, `deployment.environment.name` (`--environment`), the SDK and host attributes, and anything in `OTEL_RESOURCE_ATTRIBUTES`. Names follow the OpenTelemetry semantic conventions; the server's own instruments are under `consent.*`.

Metrics are made with the OpenTelemetry metrics API only. They are always collected and served as Prometheus text at `GET /metrics` on the admin listener, `--metrics-addr` (default `127.0.0.1:8081`), never on the API port, because labels name systems and reveal volumes. With an OTLP endpoint they are also pushed. Instruments, with their Prometheus names:

| Instrument | Prometheus name | Attributes |
| --- | --- | --- |
| `http.server.request.duration` (s) | `http_server_request_duration_seconds` | `http.request.method`, `http.route` (the path template), `http.response.status_code`, `url.scheme`, `network.protocol.version`, `error.type` on 5xx |
| `http.server.active_requests` | `http_server_active_requests` | `http.request.method`, `url.scheme` |
| `db.client.operation.duration` (s) | `db_client_operation_duration_seconds` | `db.system.name`, `db.operation.name`, `db.collection.name`, `db.response.status_code` and `error.type` on failure |
| `db.client.connection.count`, `.max`, `.timeouts`, `.wait_time` (s) | `db_client_connection_count`, `_max`, `_timeouts_total`, `_wait_time_seconds` | `db.client.connection.pool.name` (`primary`, `replica`), `db.client.connection.state` (`idle`, `used`) on count |
| `consent.checks` | `consent_checks_total` | `consent.check.valid`, `consent.check.reason` |
| `consent.events` | `consent_events_total` | `consent.event.type` |
| `consent.job.duration` (s) | `consent_job_duration_seconds` | `consent.job.name`, `error.type` on failure |
| `consent.leader` | `consent_leader` | 0 or 1 |
| `consent.config.version` | `consent_config_version` | |
| `consent.config.reload.errors` | `consent_config_reload_errors_total` | |
| `consent.feed.head` | `consent_feed_head` | |
| `consent.feed.lag`, `consent.unacked_stops` | `consent_feed_lag`, `consent_unacked_stops` | `consent.system` |
| `go.*` runtime metrics | `go_*` | |

Attributes are enums, route templates and config ids. No metric carries a principal id, a URL or a client-chosen string: unknown methods become `_OTHER`, and unmatched paths have no `http.route`.

Logs are `log/slog` to stdout, JSON or text, the only log sink. Every record has `service.name`, `service.version` and `deployment.environment.name`, and, while handling a request, `request_id` and (when a trace is active) `trace_id` and `span_id`. The access line is Debug for 2xx, 3xx and 404, Warn for other 4xx and Error for 5xx, with `http.request.method`, `http.route`, `http.response.status_code`, `consent.operation`, `consent.system` or `user.id` (the staff subject) and `http.server.request.duration`. Never a principal id at info level.

Traces are opt-in: on when `--otlp-endpoint` or `OTEL_EXPORTER_OTLP_ENDPOINT` (or the traces variant) is set. Spans: one server span per request named `{method} {http.route}` with the attributes above plus `server.address`, `server.port` and `consent.operation`; `engine.Capture`, `engine.Check`, `engine.Feed`; `jobs.<name>` per job run; one client span per query named by operation and table (`SELECT consents`), with `db.query.text` but never the arguments, and one per batch (`BATCH`). W3C `traceparent` and `baggage` are honoured. OTLP goes over http/protobuf (default) or gRPC. Exporter failures drop data and are logged at most once a minute. The evidence chain does not depend on telemetry or on logs.

Lifecycle. `serve` starts in this order: flags, resource and logger, telemetry, the signing key file, the database (retried with backoff for `--db-connect-timeout` while unreachable, never on schema or credential errors), the schema check, the key registration check, the config versions, then the listeners. On SIGINT or SIGTERM it shuts down in phases, each logged with its duration: readiness turns 503; it keeps serving for `--shutdown-delay`; the listeners stop and requests in flight finish; the job runner stops and releases the leader lock, and the config watch and poll stop; the pools close; the tracer and meter providers flush last. Draining gets four fifths of `--shutdown-timeout` and closing gets the last fifth. A second signal exits at once.

## 19. Upgrade and migration policy

- Migrations are embedded SQL, numbered, forward only, applied by `consent migrate` before `serve` starts, recorded in `schema_migrations`. `serve` refuses to run against a newer schema than it knows.
- `consent migrate` runs as the schema owner; `serve` runs as the app role (§4), which cannot update or delete `events` or `feed`.
- Event documents carry no schema version; the evidence export does (`consent-evidence/1`). New event fields are additive and optional; existing `doc` rows are never rewritten. A verifier for version 1 must verify every event ever written.
- The API is versioned by path. `/v1` is frozen on release of 1.0; additive fields only. Breaking changes mean `/v2` served alongside.
- Config schema changes are additive; a published bundle validates forever against the schema of its `config_version`.
- Backup is `pg_dump` or physical backup; restore followed by `consent evidence verify` on a sample and `consent checks verify` on a day proves integrity.

## 20. Dependency budget

Runtime modules allowed, with reason. Everything else is stdlib.

| Module | Why |
| --- | --- |
| `github.com/jackc/pgx/v5` | Postgres driver with batches, COPY, LISTEN/NOTIFY and a pool; `database/sql` would cost round trips and lose NOTIFY |
| `github.com/coreos/go-oidc/v3` | JWT and JWKS verification is security-critical; a reviewed library over bespoke parsing |
| `github.com/goccy/go-yaml` | config files; maintained, no cgo |
| `github.com/santhosh-tekuri/jsonschema/v6` | JSON Schema 2020-12 for config shape errors with paths; semantic rules stay in Go |
| `go.opentelemetry.io/otel`, `otel/metric`, `otel/trace`, `otel/sdk`, `otel/sdk/metric` (v1.48.0) | the one instrumentation API for traces and metrics, and the SDK behind it: providers, batching, sampling, histogram aggregation, the resource and the standard `OTEL_*` variables. These are specified behaviours operators rely on, not worth rewriting ([ADR 0013](adr/0013-opentelemetry-metrics.md)). `otelhttp` and `otelpgx` are not used: the first records the URL, which holds principal ids, and the HTTP and pgx instrumentation in `backend/internal/obs` is small and follows the conventions directly |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp`, `otlptracegrpc`, `otlpmetric/otlpmetrichttp`, `otlpmetricgrpc` (v1.48.0) | the OTLP wire format and its retry and endpoint rules, over http/protobuf and gRPC. gRPC costs two small modules: the gRPC library was already linked through the HTTP exporter |
| `go.opentelemetry.io/otel/exporters/prometheus` (v0.70.0) | serves the OpenTelemetry instruments as Prometheus text on the admin listener, with the standard name translation. It brings `github.com/prometheus/client_golang`, which the server uses only for the scrape handler, never for instruments |
| `go.opentelemetry.io/contrib/instrumentation/runtime` (v0.73.0) | the `go.*` runtime metrics of the semantic conventions, read from `runtime/metrics`; replaces the Prometheus Go collector |
| `golang.org/x/time/rate` | the token bucket for the opt-in rate limiter; correct under concurrency and 300 lines we do not need to own |

Test only: `github.com/fergusstrange/embedded-postgres` (no Docker on dev boxes). Written in-house because they are small and must be exact: JCS (RFC 8785, restricted value set), detached JWS, UUIDv7, placeholder rendering, HTTP routing (`net/http` patterns), CLI (`flag`).

## 21. Package layout

```
backend/cmd/consent/main.go          subcommands: serve, migrate, config validate|publish, evidence export|verify, checks verify, keys create|revoke|retire
backend/internal/consent             domain: ids, enums, Purpose, Notice, Policy, Event, Consent, State; pure functions (state, check, event type)
backend/internal/config              file loading, validation, rendering, bundle, hashing, history (supersededAt)
backend/internal/notice              placeholder rendering, normalisation, hash
backend/internal/jcs                 RFC 8785 canonicalisation for the restricted value set
backend/internal/sign                Signer interface, Ed25519 detached JWS, JWKS with key validity, key URIs
backend/internal/obs                 slog handler with request and trace ids; OpenTelemetry resource, providers and exporters; HTTP server and pgx instrumentation
backend/internal/engine              capture, check, artefact, feed filtering; depends on store.Store
backend/internal/store               Store interface and row types
backend/internal/store/postgres      pgx implementation, embedded migrations
backend/internal/api                 net/http handlers, problem+json, auth middleware, OpenAPI examples in tests
backend/internal/auth                api keys, OIDC roles
backend/internal/jobs                leader, sequencer, expiry, grace, reminders, digest, stats, purge, partitions
backend/internal/evidence            export document, verify (no store dependency; used by CLI)
api/openapi.yaml             contract
backend/schema/config.schema.json    config shape
backend/defaults/dpdpa.yaml          DPDPA defaults
backend/examples/lending/            complete example config
content/                     notices and messages (content engineer)
```

Dependency direction: `api -> engine -> store`, `engine -> consent, config, notice, sign`, `jobs -> store, engine`, `evidence -> consent, jcs, sign` only.

## 22. Decisions on ambiguous requirements

1. `uuid` in the original product requirements samples is any string up to 128 characters; the API field is `principal`.
2. `changed` is the event when an active until-withdrawn consent is re-accepted (new notice, language or channel); `renewed` when a duration consent is re-accepted. Clients never pick event types.
3. Withdrawal is `choice: decline` on an active consent. One capture endpoint serves give, change, renew, withdraw and import, which satisfies "no more steps than consenting" structurally [WDR-2].
4. `expired` and `superseded` events are appended when validity is lost (expiry time, grace end), by the jobs; the states begin earlier and are derived. The PRD state table and the feed both hold.
5. Re-ask after decline: a capture that accepts a declined purpose before `reask_after` is refused (`reask_too_soon`) unless `actor.type = principal`; a person may change their own mind at any time, a system may not nag. `reask_after` is stored on the row at the decline, so a later policy change does not move it.
6. `preselect_optional = false` refuses any `preselected: true`; `explicit_accept_mandatory = true` refuses `preselected: true` on mandatory purposes. Both are field checks at capture.
7. `old_notice_capture` governs captures against a notice version that is not current but whose pinned purpose versions are still the ones in force (no later version with `needs_reconsent`): `accept_and_flag` records the consent with `stale_notice = true`, validity unaffected, stats count stale consents; `refuse` returns 409 `notice_not_current`. When the pinned purpose version has been superseded by a version needing re-consent, the capture is refused `notice_not_current` under either setting: recording it would create a consent that is superseded at birth, and "validity unaffected" could not hold.
8. `needs_reconsent` lives on the purpose version. Notice versions bump on any text change but never supersede by themselves.
9. Checks are logged in `checks`, not chained, because 20k/s chained writes would serialise on principal rows and bloat the evidence table; they are still exported with `?checks=true` and anchored daily by a `checks_digest` event on the fiduciary chain (§11), which is how STO-5's "recorded as events" is met without a chained write per check.
10. Legitimate-use purposes are shown in the artefact as `active`, `valid`, `basis: legitimate_use`, with the s.7 clause from config; they have no events.
11. A withdrawn purpose that continues by law checks as `valid` with `basis: law`; the withdrawal still appears on the feed with `ack_required` so systems stop consent-based use.
12. The s.5(2) notice is marked sent per principal with `POST /v1/principals/{id}/notice-sent`; it clears `notice_pending` on every imported consent whose purpose that notice covers.
13. Artefacts carry `chain: {n, head}` rather than an opaque `artefact_id`; the head hash identifies the state exactly.
14. Child-barred default applies through `purposes[].category`: `tracking`, `behavioural_monitoring`, `targeted_advertising` default `child_barred: true`; an explicit value wins. `category` is optional; absent means no category.
15. `child_or_ward` is set by captures (field on the request) and recorded on each event; the latest value is the principal's. A child or ward cannot act as `principal`: the capture is refused `guardian_required` [CAP-4, WDR-4]. Accepting a child-barred purpose for a child is refused `child_barred` whoever the actor is [DEF-4, USE-3]. Clearing the flag (true to false) is an operator's act only: a principal actor on a flagged principal is refused before the flag is read, and a guardian actor must send `child_or_ward: true` (§7).
16. Stats are hourly snapshots with `as_of`, not live counts, at 100M scale.
17. Notice templates may carry two display-time placeholders, `child_name` and `original_consent_date`. They stay verbatim in the published text and hash; the screen fills them. The alternative, per-person rendering, would put names into evidence and make the hash per person. `original_consent_date` is reconstructible from the chain; `child_name` is not and never enters the system. `verification_method` is publish-time (§10).
18. `reconsent_needed` is sent by the reminders job over the grace window, one per superseded row, never in the publish transaction.
19. Who submitted a capture is separate from who chose [STO-6]. `actor` is the chooser (person, guardian or operator on their behalf); `recorded_by` is the staff member whose session or branch app submitted it, when there was one. A guardian consenting at a branch records `actor: guardian` and `recorded_by: {subject: <staff>}`.
20. Idempotent writes never execute twice: a second request with the same `Idempotency-Key` while the first is in flight gets 409 `in_progress` rather than waiting, because the caller already has a retry loop and a server-side wait would hold a connection for the first request's duration. `Begin` autocommits the in-flight row before the write so the duplicate is refused at once; the finished row is written inside the capture transaction (§7), so events and stored response are one commit; an in-flight row older than 60 s is an abandoned request (instance died before commit) and the next `Begin` takes it over.

## 23. v1 and later

What v1 does and what is left for later versions. Items under "Later" are not promised.

| Area | v1 | Later |
| --- | --- | --- |
| Tenancy | One fiduciary per install | Not planned |
| Delivery | Feed and message events; the fiduciary delivers | Webhooks if adopters ask |
| Staff identity | One OIDC issuer, four fixed roles | Role mapping from IdP groups |
| Signing key | Ed25519 key in a file or environment variable | Key in a KMS or HSM behind the same signer interface |
| Check log | Same database as events | A separate database for `checks` (`--db-checks-url`) |
| Tracing | Metrics and logs only | Opt-in OpenTelemetry tracing |
| Identity and age verification | The fiduciary verifies and records a reference | Out of scope |
| Retention, erasure, grievance and breach workflows | Out of scope; see [compliance-mapping.md](compliance-mapping.md) | Separate components |
| Encryption of free-text identifier fields | None at application level; integrity from the chain and signatures | Needs its own ADR, because it changes the frozen canonicalisation rules |
| Console | Vanilla ES modules, no build step | Unchanged |
