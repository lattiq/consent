-- 0001_init: the v1 schema, design section 4. Applied once by Migrate as the
-- schema owner. Partition counts are fixed here and recorded in
-- schema_migrations.partitions.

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

CREATE TABLE events (                       -- append-only: the app role has INSERT and SELECT only
  id             uuid PRIMARY KEY,                  -- UUIDv7, time-ordered
  principal_id   text NOT NULL,
  n              bigint NOT NULL,                   -- 1-based position on the principal's chain
  type           text NOT NULL,
  at             timestamptz NOT NULL,
  purpose_id     text,                              -- consent, expired and superseded events only; NULL otherwise
  doc            jsonb NOT NULL,                    -- the complete hashed document (section 5)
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
CREATE INDEX consents_expiry   ON consents (expires_at) WHERE base = 'given';
CREATE INDEX consents_grace    ON consents (grace_ends) WHERE base = 'given';
CREATE INDEX consents_version  ON consents (purpose_id, purpose_version) WHERE base = 'given' AND grace_ends IS NULL;
CREATE INDEX consents_pending  ON consents (purpose_id) WHERE notice_pending;

-- principals_00 .. principals_63 and consents_00 .. consents_63.
DO $$
BEGIN
  FOR i IN 0..63 LOOP
    EXECUTE format('CREATE TABLE %I PARTITION OF principals FOR VALUES WITH (MODULUS 64, REMAINDER %s)',
                   format('principals_%s', lpad(i::text, 2, '0')), i);
    EXECUTE format('CREATE TABLE %I PARTITION OF consents FOR VALUES WITH (MODULUS 64, REMAINDER %s)',
                   format('consents_%s', lpad(i::text, 2, '0')), i);
  END LOOP;
END $$;

CREATE TABLE checks (
  at           timestamptz NOT NULL,
  system_id    text NOT NULL,
  principal_id text NOT NULL,
  purpose_id   text NOT NULL,
  valid        boolean NOT NULL,
  reason       text                                 -- NULL when valid
) PARTITION BY RANGE (at);
CREATE INDEX checks_principal ON checks (principal_id, at);   -- declared once, built per leaf
CREATE INDEX checks_at        ON checks USING brin (at);       -- bounds the digest job's day scan

-- Monthly partitions checks_YYYY_MM, each hash-partitioned 16 ways by principal_id into
-- checks_YYYY_MM_00 .. _15. Runs as the schema owner so the partitions job, which connects
-- as the app role, can create next month's partition without owning checks. Idempotent;
-- callers serialise on advisory key 0x434f4e55 ('CONU'), distinct from the leader and fence keys.
CREATE FUNCTION ensure_check_partition(month date) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_catalog AS $$
DECLARE
  first  date := date_trunc('month', month)::date;
  parent text := format('checks_%s', to_char(first, 'YYYY_MM'));
  leaf   text;
BEGIN
  PERFORM pg_advisory_xact_lock(x'434f4e55'::int);
  IF to_regclass(parent) IS NULL THEN
    EXECUTE format('CREATE TABLE %I PARTITION OF checks FOR VALUES FROM (%L) TO (%L) PARTITION BY HASH (principal_id)',
                   parent, first::timestamp AT TIME ZONE 'UTC', (first + interval '1 month')::timestamp AT TIME ZONE 'UTC');
  END IF;
  FOR i IN 0..15 LOOP
    leaf := format('%s_%s', parent, lpad(i::text, 2, '0'));
    IF to_regclass(leaf) IS NULL THEN
      EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES WITH (MODULUS 16, REMAINDER %s)', leaf, parent, i);
    END IF;
  END LOOP;
END $$;
REVOKE ALL ON FUNCTION ensure_check_partition(date) FROM PUBLIC;

SELECT ensure_check_partition(now()::date), ensure_check_partition((now() + interval '1 month')::date);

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
  bundle       jsonb NOT NULL,          -- config + rendered notices and messages (section 9)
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
  retired_at timestamptz                -- a retired key verifies only documents dated before retirement (section 11)
);

CREATE TABLE idempotency (
  scope        text NOT NULL,           -- system id or OIDC subject
  key          text NOT NULL,
  request_hash bytea NOT NULL,
  status       int,                     -- NULL while the request is in flight
  response     jsonb,                   -- NULL while the request is in flight
  at           timestamptz NOT NULL DEFAULT now(),   -- an in-flight row older than 60 s is abandoned and reclaimed by the next Begin (section 7)
  PRIMARY KEY (scope, key)
);
CREATE INDEX idempotency_age ON idempotency (at);

CREATE TABLE stats (
  as_of timestamptz PRIMARY KEY,
  body  jsonb NOT NULL
);
