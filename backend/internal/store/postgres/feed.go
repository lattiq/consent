package postgres

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// Read returns events with cursor < seq <= cursor + FeedWindow matching f, in seq order, the next
// cursor and the head. Items and head come from one snapshot so next never points past an item
// the page did not include. The three predicates map to feed_purpose, feed_config and
// feed_to_system. [design section 8, ADR-0002]
func (p *Postgres) Read(ctx context.Context, cursor int64, limit int, f store.FeedFilter) (items []consent.Sequenced, next, head int64, err error) {
	err = readOnly(ctx, p.primary, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, `SELECT f.seq, e.doc FROM feed f JOIN events e ON e.id = f.event_id
			WHERE f.seq > $1 AND f.seq <= $1 + $2
			  AND (f.purpose_id = ANY($3) OR f.type = $4 OR (f.type = $5 AND f.to_system = $6))
			ORDER BY f.seq LIMIT $7`,
			cursor, store.FeedWindow, f.Purposes, consent.ConfigPublished, consent.Message, nullString(string(f.ToSystem)), limit)
		if items, err = pgx.CollectRows(rows, scanSequenced); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(max(seq), 0) FROM feed`).Scan(&head)
	})
	if err != nil {
		return nil, 0, 0, err
	}
	next = min(head, cursor+store.FeedWindow)
	if len(items) == limit && limit > 0 {
		next = items[len(items)-1].Seq
	}
	return items, next, head, nil
}

func scanSequenced(row pgx.CollectableRow) (consent.Sequenced, error) {
	var (
		s   consent.Sequenced
		doc []byte
	)
	if err := row.Scan(&s.Seq, &doc); err != nil {
		return s, err
	}
	return s, json.Unmarshal(doc, &s.Event)
}

// Touch records the cursor served to a system.
func (p *Postgres) Touch(ctx context.Context, system consent.ID, cursor int64) error {
	_, err := p.primary.Exec(ctx, `INSERT INTO feed_cursors (system_id, cursor, at) VALUES ($1, $2, now())
		ON CONFLICT (system_id) DO UPDATE SET cursor = excluded.cursor, at = excluded.at`, system, cursor)
	return err
}

// Ack records acknowledgements and deletes the matching pending_acks rows in one statement. An id
// already acknowledged counts as acknowledged; ids neither pending nor acknowledged for the system,
// which includes every non-stop event, are returned. Ids that are not UUIDs are rejected without a query.
func (p *Postgres) Ack(ctx context.Context, system consent.ID, events []string) (rejected []string, err error) {
	ids := make([]string, 0, len(events))
	for _, e := range events {
		if isUUID(e) {
			ids = append(ids, e)
		} else {
			rejected = append(rejected, e)
		}
	}
	rows, _ := p.primary.Query(ctx, `WITH ids AS (SELECT unnest($2::uuid[]) AS event_id),
		pend AS (DELETE FROM pending_acks WHERE system_id = $1 AND event_id IN (SELECT event_id FROM ids) RETURNING event_id),
		ins AS (INSERT INTO acks (system_id, event_id) SELECT $1, event_id FROM pend ON CONFLICT DO NOTHING)
		SELECT ids.event_id::text FROM ids
		WHERE NOT EXISTS (SELECT 1 FROM pend WHERE pend.event_id = ids.event_id)
		  AND NOT EXISTS (SELECT 1 FROM acks a WHERE a.system_id = $1 AND a.event_id = ids.event_id)`, system, ids)
	unknown, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	return append(rejected, unknown...), nil
}

// isUUID accepts the canonical 8-4-4-4-12 hex form.
func isUUID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	_, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	return err == nil
}

// Systems returns cursor, lag and unacknowledged counts per system. The pending_acks counts are
// index-only reads on pending_acks_age; lag is head minus cursor, or head for a system that never read.
func (p *Postgres) Systems(ctx context.Context, systems []consent.ID, overdue time.Duration) ([]store.SystemStatus, int64, error) {
	var (
		out  []store.SystemStatus
		head int64
	)
	err := readOnly(ctx, p.primary, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(seq), 0) FROM feed`).Scan(&head); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `SELECT s.system_id, c.cursor, c.at, a.total, a.overdue, a.oldest
			FROM unnest($1::text[]) WITH ORDINALITY AS s(system_id, ord)
			LEFT JOIN feed_cursors c ON c.system_id = s.system_id
			LEFT JOIN LATERAL (
			  SELECT count(*) AS total, count(*) FILTER (WHERE at < now() - $2::interval) AS overdue, min(at) AS oldest
			  FROM pending_acks WHERE system_id = s.system_id
			) a ON true
			ORDER BY s.ord`, systems, overdue)
		var err error
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.SystemStatus, error) {
			var (
				s                store.SystemStatus
				lastRead, oldest *time.Time
			)
			err := row.Scan(&s.System, &s.Cursor, &lastRead, &s.Unacked, &s.UnackedOverdue, &oldest)
			s.LastReadAt, s.OldestUnacked = timeOf(lastRead), timeOf(oldest)
			s.Lag = head
			if s.Cursor != nil {
				s.Lag = head - *s.Cursor
			}
			return s, err
		})
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return out, head, nil
}
