package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// TryLead acquires the leader advisory lock on a dedicated connection and returns a lease context.
// The lease ends when release is called, when ctx ends, or when a ping of the lock connection
// fails, since a lost session means Postgres has already dropped the lock. A failed ping or a
// release unlocks and closes the connection. [design section 15]
func (p *Postgres) TryLead(ctx context.Context) (lease context.Context, release func(), err error) {
	conn, err := p.primary.Acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	var held bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, store.LeaderLockKey).Scan(&held); err != nil || !held {
		conn.Release()
		return nil, nil, err
	}
	lease, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		watchLease(lease, conn.Conn(), cancel)
		unlock, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if _, err := conn.Exec(unlock, `SELECT pg_advisory_unlock($1)`, store.LeaderLockKey); err != nil {
			_ = conn.Conn().Close(unlock)
		}
		conn.Release()
	}()
	return lease, func() { cancel(); <-done }, nil
}

// watchLease pings conn every store.LeaseCheckEvery until the lease ends, and ends it on a failed ping.
func watchLease(lease context.Context, conn *pgx.Conn, end context.CancelFunc) {
	tick := time.NewTicker(store.LeaseCheckEvery)
	defer tick.Stop()
	for {
		select {
		case <-lease.Done():
			return
		case <-tick.C:
			ping, stop := context.WithTimeout(lease, store.LeaseCheckEvery)
			err := conn.Ping(ping)
			stop()
			if err != nil && lease.Err() == nil {
				end()
				return
			}
		}
	}
}

// Sequence drains the unsequenced queue into feed in (at, event_id) order, numbering from
// max(seq) + 1, writes a pending_acks row for each stop event per system mapped to its purpose,
// and deletes the queue rows, all in one fenced statement. [design section 8, ADR-0002]
func (p *Postgres) Sequence(ctx context.Context, limit int, systemsByPurpose map[consent.ID][]consent.ID) (int, error) {
	var purposes, systems []string
	for purpose, ss := range systemsByPurpose {
		for _, s := range ss {
			purposes, systems = append(purposes, string(purpose)), append(systems, string(s))
		}
	}
	var n int
	err := p.fenced(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `WITH q AS (
			  SELECT u.event_id, u.at, e.type, e.purpose_id, e.doc->>'to_system' AS to_system
			  FROM unsequenced u JOIN events e ON e.id = u.event_id
			  ORDER BY u.at, u.event_id LIMIT $1
			), base AS (SELECT coalesce(max(seq), 0) AS seq FROM feed),
			ins AS (
			  INSERT INTO feed (seq, event_id, purpose_id, type, to_system, at)
			  SELECT base.seq + row_number() OVER (ORDER BY q.at, q.event_id), q.event_id, q.purpose_id, q.type, q.to_system, q.at
			  FROM q, base
			  RETURNING seq, event_id, purpose_id, type, at
			),
			del AS (DELETE FROM unsequenced WHERE event_id IN (SELECT event_id FROM ins)),
			acks AS (
			  INSERT INTO pending_acks (system_id, event_id, seq, at)
			  SELECT m.system_id, ins.event_id, ins.seq, ins.at
			  FROM ins JOIN unnest($2::text[], $3::text[]) AS m(purpose_id, system_id) ON m.purpose_id = ins.purpose_id
			  WHERE ins.type IN ($4, $5, $6)
			)
			SELECT count(*) FROM ins`,
			limit, purposes, systems, consent.Withdrawn, consent.Expired, consent.Superseded).Scan(&n)
	})
	return n, err
}

// ExpiredCandidates returns given rows whose expires_at <= now, via consents_expiry.
func (p *Postgres) ExpiredCandidates(ctx context.Context, now time.Time, limit int) ([]consent.Consent, error) {
	rows, _ := p.primary.Query(ctx, `SELECT `+consentColumns+` FROM consents WHERE base = 'given' AND expires_at <= $1 ORDER BY expires_at LIMIT $2`, now, limit)
	return pgx.CollectRows(rows, scanConsent)
}

// StampGrace sets grace_ends on given rows of purpose with purpose_version < below and no
// grace_ends yet. The UPDATE re-evaluates its predicate on the row version it locks, so a capture
// that replaced the row between selection and update leaves a fresh row the predicate no longer
// matches. [design section 15]
func (p *Postgres) StampGrace(ctx context.Context, purpose consent.ID, below int, graceEnds time.Time, limit int) (int, error) {
	var n int64
	err := p.fenced(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `WITH c AS (
			  SELECT principal_id, purpose_id FROM consents
			  WHERE purpose_id = $1 AND base = 'given' AND grace_ends IS NULL AND purpose_version < $2 LIMIT $4
			)
			UPDATE consents SET grace_ends = $3 FROM c
			WHERE consents.principal_id = c.principal_id AND consents.purpose_id = c.purpose_id
			  AND consents.base = 'given' AND consents.grace_ends IS NULL AND consents.purpose_version < $2`,
			purpose, below, graceEnds, limit)
		n = tag.RowsAffected()
		return err
	})
	return int(n), err
}

// GraceEndedCandidates returns given rows whose grace_ends <= now, via consents_grace.
func (p *Postgres) GraceEndedCandidates(ctx context.Context, now time.Time, limit int) ([]consent.Consent, error) {
	rows, _ := p.primary.Query(ctx, `SELECT `+consentColumns+` FROM consents WHERE base = 'given' AND grace_ends <= $1 ORDER BY grace_ends LIMIT $2`, now, limit)
	return pgx.CollectRows(rows, scanConsent)
}

// ReminderCandidates returns given rows not yet reminded that are superseded (grace_ends set) or expire by before.
func (p *Postgres) ReminderCandidates(ctx context.Context, before time.Time, limit int) ([]consent.Consent, error) {
	rows, _ := p.primary.Query(ctx, `SELECT `+consentColumns+` FROM consents
		WHERE base = 'given' AND reminded_at IS NULL AND (grace_ends IS NOT NULL OR expires_at <= $1) LIMIT $2`, before, limit)
	return pgx.CollectRows(rows, scanConsent)
}

// PurgeIdempotency deletes idempotency rows older than before, in-flight ones included: at 24 h they are long abandoned.
func (p *Postgres) PurgeIdempotency(ctx context.Context, before time.Time, limit int) (int, error) {
	var n int64
	err := p.fenced(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM idempotency WHERE (scope, key) IN (SELECT scope, key FROM idempotency WHERE at < $1 LIMIT $2)`, before, limit)
		n = tag.RowsAffected()
		return err
	})
	return int(n), err
}

// ComputeStats counts, per purpose, rows by visible state with the section 6 predicates (superseded
// also takes the given rows below the supersession version that the grace job has not stamped yet,
// as the derivation does), stale and pending flags, rows expiring within the reminder window and
// rows in a running grace window; consent events of the last 30 days by channel and type; and
// pending stop acks per system. It reads one replica snapshot and stores the result on the
// primary. The supersession version comes from the config history; rows superseded by an earlier
// version count once stamped. [design section 15, section 22.16]
func (p *Postgres) ComputeStats(ctx context.Context, now time.Time, purposes []consent.Purpose, systems []consent.ID, pol consent.Policy, sup store.Supersession) (*store.Stats, error) {
	s := &store.Stats{AsOf: now, Purposes: map[consent.ID]store.PurposeStats{}, Channels30d: map[consent.Channel]map[consent.EventType]int64{}, Unacknowledged: map[consent.ID]int64{}}
	err := readOnly(ctx, p.replica, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM config_versions`).Scan(&s.ConfigVersion); err != nil {
			return err
		}
		for _, pu := range purposes {
			ps, err := purposeStats(ctx, tx, pu, now, pol, sup.SupersededBelow(pu.ID))
			if err != nil {
				return err
			}
			s.Purposes[pu.ID] = ps
		}
		if err := channelStats(ctx, tx, now, s.Channels30d); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `SELECT system_id, count(*) FROM pending_acks WHERE system_id = ANY($1) GROUP BY system_id`, systems)
		var (
			sys   consent.ID
			count int64
		)
		_, err := pgx.ForEachRow(rows, []any{&sys, &count}, func() error { s.Unacknowledged[sys] = count; return nil })
		return err
	})
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if _, err := p.primary.Exec(ctx, `INSERT INTO stats (as_of, body) VALUES ($1, $2) ON CONFLICT (as_of) DO UPDATE SET body = excluded.body`, now, body); err != nil {
		return nil, err
	}
	return s, nil
}

func purposeStats(ctx context.Context, tx pgx.Tx, pu consent.Purpose, now time.Time, pol consent.Policy, supersededBelow int) (store.PurposeStats, error) {
	ps := store.PurposeStats{ByState: map[consent.State]int64{}}
	reminderDays := pol.ExpiryReminderDays
	if pu.ExpiryReminderDays != nil {
		reminderDays = *pu.ExpiryReminderDays
	}
	var active, superseded, expired, declined, withdrawn int64
	err := tx.QueryRow(ctx, `SELECT
		  count(*) FILTER (WHERE `+statePredicates[consent.Active]+`),
		  count(*) FILTER (WHERE `+statePredicates[consent.StateSuperseded]+`
		    OR (base = 'given' AND grace_ends IS NULL AND purpose_version < @below::int AND (expires_at IS NULL OR expires_at > @now::timestamptz))),
		  count(*) FILTER (WHERE `+statePredicates[consent.StateExpired]+`),
		  count(*) FILTER (WHERE `+statePredicates[consent.StateDeclined]+`),
		  count(*) FILTER (WHERE `+statePredicates[consent.StateWithdrawn]+`),
		  count(*) FILTER (WHERE stale_notice AND base = 'given'),
		  count(*) FILTER (WHERE notice_pending),
		  count(*) FILTER (WHERE base = 'given' AND expires_at > @now::timestamptz AND expires_at <= @remind::timestamptz),
		  count(*) FILTER (WHERE base = 'given' AND grace_ends > @now::timestamptz)
		FROM consents WHERE purpose_id = @purpose`,
		pgx.NamedArgs{"purpose": pu.ID, "now": now, "below": supersededBelow, "remind": now.AddDate(0, 0, reminderDays)}).
		Scan(&active, &superseded, &expired, &declined, &withdrawn, &ps.StaleNotice, &ps.NoticePending, &ps.ExpiringWithinReminder, &ps.NeedsReconsent)
	ps.ByState[consent.Active], ps.ByState[consent.StateSuperseded], ps.ByState[consent.StateExpired] = active, superseded, expired
	ps.ByState[consent.StateDeclined], ps.ByState[consent.StateWithdrawn] = declined, withdrawn
	return ps, err
}

// channelStats counts consent events of the last 30 days by channel and type. events has no index
// on at; ids are UUIDv7, so the lower bound on id makes it a primary key range scan.
func channelStats(ctx context.Context, tx pgx.Tx, now time.Time, out map[consent.Channel]map[consent.EventType]int64) error {
	since := now.AddDate(0, 0, -30)
	rows, _ := tx.Query(ctx, `SELECT doc->>'channel', type, count(*) FROM events
		WHERE id >= $1 AND at >= $2 AND type = ANY($3) GROUP BY 1, 2`,
		uuidv7Floor(since), since, []consent.EventType{consent.Given, consent.Declined, consent.Changed, consent.Renewed, consent.Withdrawn, consent.Imported})
	var (
		channel *string
		typ     consent.EventType
		count   int64
	)
	_, err := pgx.ForEachRow(rows, []any{&channel, &typ, &count}, func() error {
		ch := consent.Channel("")
		if channel != nil {
			ch = consent.Channel(*channel)
		}
		if out[ch] == nil {
			out[ch] = map[consent.EventType]int64{}
		}
		out[ch][typ] = count
		return nil
	})
	return err
}

// uuidv7Floor is the smallest UUIDv7 with t's millisecond timestamp. [design section 4: ids are UUIDv7]
func uuidv7Floor(t time.Time) string {
	ms := uint64(t.UnixMilli())
	return fmt.Sprintf("%08x-%04x-7000-8000-000000000000", (ms>>16)&0xffffffff, ms&0xffff)
}

// LatestStats returns the newest snapshot; ErrNotFound before the first.
func (p *Postgres) LatestStats(ctx context.Context) (*store.Stats, error) {
	var body []byte
	err := p.primary.QueryRow(ctx, `SELECT body FROM stats ORDER BY as_of DESC LIMIT 1`).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var s store.Stats
	return &s, json.Unmarshal(body, &s)
}

// EnsureCheckPartition creates the checks partition covering month and its 16 hash leaves if
// missing, through the schema owner's ensure_check_partition function. [design section 15]
func (p *Postgres) EnsureCheckPartition(ctx context.Context, month time.Time) error {
	_, err := p.primary.Exec(ctx, `SELECT ensure_check_partition($1::date)`, month.UTC().Format(time.DateOnly))
	return err
}
