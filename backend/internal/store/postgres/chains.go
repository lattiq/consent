package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// ErrChain is returned when a write set does not continue the locked chain: the first event's n
// or prev does not follow the row's n and head, or the new head is not the last event's hash.
// Nothing is written. [design sections 11 and 15]
var ErrChain = errors.New("postgres: write set does not continue the principal's chain")

// lockPrincipal creates the row if absent and locks it either way, so two first captures for a
// new principal cannot both believe the chain is empty. [design section 7, step 1]
const lockPrincipal = `INSERT INTO principals (id) VALUES ($1)
	ON CONFLICT (id) DO UPDATE SET id = excluded.id
	RETURNING ` + principalColumns

// Append locks the principal, calls fn with the locked state and the prior rows, and commits
// what fn returns in the same transaction: events, the unsequenced queue rows, consents upserts,
// the principal head, the finished idempotency row and, on the fiduciary chain, the config
// version. A nil WriteSet rolls back, which also discards a principal row created by the lock.
// [design section 7, step 1 to 4; section 9]
func (p *Postgres) Append(ctx context.Context, principal string, fn store.AppendFunc) error {
	tx, err := p.primary.Begin(ctx)
	if err != nil {
		return err
	}
	// Rollback after Commit is a no-op, and a failed rollback only means the connection is gone.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ws, locked, err := lockAndCompute(ctx, tx, principal, fn)
	if err != nil || ws == nil {
		return err
	}
	if err := write(ctx, tx, locked, ws); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockAndCompute(ctx context.Context, tx pgx.Tx, principal string, fn store.AppendFunc) (*store.WriteSet, *consent.Principal, error) {
	rows, _ := tx.Query(ctx, lockPrincipal, principal)
	locked, err := pgx.CollectExactlyOneRow(rows, scanPrincipal)
	if err != nil {
		return nil, nil, err
	}
	prior, err := consentsOf(ctx, tx, principal)
	if err != nil {
		return nil, nil, err
	}
	ws, err := fn(locked, prior)
	if err != nil || ws == nil {
		return nil, nil, err
	}
	return ws, locked, nil
}

// write commits one write set under the principal lock. Each event's hash is sha256(JCS(doc)),
// and the write is refused unless the events link from the locked head to ws.Principal.Head,
// so a job whose candidate was overtaken, or an engine bug, can never break a chain.
func write(ctx context.Context, tx pgx.Tx, locked *consent.Principal, ws *store.WriteSet) error {
	hashes, err := chainHashes(locked, ws)
	if err != nil {
		return err
	}
	b := &pgx.Batch{}
	for i, ev := range ws.Events {
		doc, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		b.Queue(`INSERT INTO events (id, principal_id, n, type, at, purpose_id, doc, hash) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			ev.ID, ev.Principal, ev.N, ev.Type, ev.At, indexedPurpose(ev), doc, hashes[i])
		b.Queue(`INSERT INTO unsequenced (event_id, at) VALUES ($1, $2)`, ev.ID, ev.At)
	}
	for _, c := range ws.Upserts {
		queueUpsert(b, c)
	}
	np := ws.Principal
	head, err := hashBytes(*np.Head)
	if err != nil {
		return err
	}
	b.Queue(`UPDATE principals SET n = $2, head = $3, child_or_ward = $4, lang = $5 WHERE id = $1`,
		locked.ID, np.N, head, np.ChildOrWard, nullString(string(np.Lang)))
	if f := ws.Idempotency; f != nil {
		b.Queue(`UPDATE idempotency SET status = $3, response = $4 WHERE scope = $1 AND key = $2`,
			f.Scope, f.Key, f.Status, json.RawMessage(f.Body)).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() == 0 {
				return store.ErrConflict
			}
			return nil
		})
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return err
	}
	if ws.Config != nil {
		return insertConfig(ctx, tx, ws)
	}
	return nil
}

// chainHashes verifies the write set continues the locked chain and returns each event's hash.
func chainHashes(locked *consent.Principal, ws *store.WriteSet) ([][]byte, error) {
	if ws.Principal.Head == nil || ws.Principal.N != locked.N+int64(len(ws.Events)) {
		return nil, ErrChain
	}
	prev := locked.Head
	hashes := make([][]byte, len(ws.Events))
	for i, ev := range ws.Events {
		if ev.N != locked.N+int64(i)+1 || !consent.SameHash(ev.Prev, prev) || ev.Principal != locked.ID {
			return nil, ErrChain
		}
		h, err := consent.EventHash(ev)
		if err != nil {
			return nil, fmt.Errorf("postgres: canonicalise event %s: %w", ev.ID, err)
		}
		if hashes[i], err = hashBytes(h); err != nil {
			return nil, err
		}
		prev = &h
	}
	if !consent.SameHash(ws.Principal.Head, prev) {
		return nil, ErrChain
	}
	return hashes, nil
}

// indexedPurpose is the purpose_id column: set for consent, expired and superseded events, NULL
// otherwise, so message events reach only their to_system on the feed. [design section 4]
func indexedPurpose(ev consent.Event) *string {
	switch ev.Type {
	case consent.Given, consent.Declined, consent.Changed, consent.Renewed, consent.Withdrawn,
		consent.Imported, consent.Expired, consent.Superseded:
		return nullString(string(ev.Purpose))
	}
	return nil
}

func queueUpsert(b *pgx.Batch, c consent.Consent) {
	var noticeID, noticeLang *string
	var noticeVersion *int
	if c.Notice != nil {
		noticeID, noticeVersion, noticeLang = nullString(string(c.Notice.ID)), &c.Notice.Version, nullString(string(c.Notice.Language))
	}
	b.Queue(`INSERT INTO consents (`+consentColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		ON CONFLICT (principal_id, purpose_id) DO UPDATE SET
		  base = excluded.base, purpose_version = excluded.purpose_version, event_id = excluded.event_id, at = excluded.at,
		  since = excluded.since, expires_at = excluded.expires_at, reask_after = excluded.reask_after, grace_ends = excluded.grace_ends,
		  notice_id = excluded.notice_id, notice_version = excluded.notice_version, notice_lang = excluded.notice_lang,
		  stale_notice = excluded.stale_notice, notice_pending = excluded.notice_pending, reminded_at = excluded.reminded_at,
		  channel = excluded.channel`,
		c.Principal, c.Purpose, c.Base, c.PurposeVersion, c.EventID, c.At, nullTime(c.Since), nullTime(c.ExpiresAt), nullTime(c.ReaskAfter),
		nullTime(c.GraceEnds), noticeID, noticeVersion, noticeLang, c.StaleNotice, c.NoticePending, nullTime(c.RemindedAt), c.Channel)
}

// Events pages a principal's events in chain order from n > after.
func (p *Postgres) Events(ctx context.Context, principal string, after int64, limit int) ([]consent.Event, error) {
	rows, _ := p.primary.Query(ctx, `SELECT doc FROM events WHERE principal_id = $1 AND n > $2 ORDER BY n LIMIT $3`, principal, after, limit)
	return pgx.CollectRows(rows, scanEvent)
}

// AllEvents returns the whole chain, for exports.
func (p *Postgres) AllEvents(ctx context.Context, principal string) ([]consent.Event, error) {
	rows, _ := p.primary.Query(ctx, `SELECT doc FROM events WHERE principal_id = $1 ORDER BY n`, principal)
	return pgx.CollectRows(rows, scanEvent)
}

func scanEvent(row pgx.CollectableRow) (consent.Event, error) {
	var (
		doc []byte
		ev  consent.Event
	)
	if err := row.Scan(&doc); err != nil {
		return ev, err
	}
	return ev, json.Unmarshal(doc, &ev)
}
