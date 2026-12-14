package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

const principalColumns = `id, child_or_ward, lang, n, head`

// consentColumns is the column list every consents read uses, in scanConsent order.
const consentColumns = `principal_id, purpose_id, base, purpose_version, event_id, at, since, expires_at, reask_after,
	grace_ends, notice_id, notice_version, notice_lang, stale_notice, notice_pending, reminded_at, channel`

// Principal returns nil, nil when the principal has no events.
func (p *Postgres) Principal(ctx context.Context, id string) (*consent.Principal, error) {
	rows, _ := p.primary.Query(ctx, `SELECT `+principalColumns+` FROM principals WHERE id = $1`, id)
	pr, err := pgx.CollectExactlyOneRow(rows, scanPrincipal)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return pr, err
}

// Snapshot returns the principals that exist among ids and the consent rows for ids x purposes,
// read in one REPEATABLE READ transaction so both come from one snapshot. [design section 7, step 3]
// The two statements travel as one pgx batch.
func (p *Postgres) Snapshot(ctx context.Context, ids []string, purposes []consent.ID) (map[string]*consent.Principal, []consent.Consent, error) {
	principals := map[string]*consent.Principal{}
	var consents []consent.Consent
	err := readOnly(ctx, p.primary, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`SELECT `+principalColumns+` FROM principals WHERE id = ANY($1::text[])`, ids).Query(func(rows pgx.Rows) error {
			ps, err := pgx.CollectRows(rows, scanPrincipal)
			for _, pr := range ps {
				principals[pr.ID] = pr
			}
			return err
		})
		b.Queue(`SELECT `+consentColumns+` FROM consents WHERE principal_id = ANY($1::text[]) AND purpose_id = ANY($2)`, ids, purposes).Query(func(rows pgx.Rows) error {
			var err error
			consents, err = pgx.CollectRows(rows, scanConsent)
			return err
		})
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return nil, nil, err
	}
	return principals, consents, nil
}

// ConsentsOf returns every row for one principal.
func (p *Postgres) ConsentsOf(ctx context.Context, principal string) ([]consent.Consent, error) {
	return consentsOf(ctx, p.primary, principal)
}

func consentsOf(ctx context.Context, q queryer, principal string) ([]consent.Consent, error) {
	rows, _ := q.Query(ctx, `SELECT `+consentColumns+` FROM consents WHERE principal_id = $1 ORDER BY purpose_id`, principal)
	return pgx.CollectRows(rows, scanConsent)
}

// statePredicates map each listable visible state to a predicate over stored columns, with
// named arguments @now and @below (SupersededBelow). [design section 6, state to predicate table]
var statePredicates = map[consent.State]string{
	consent.Active:          `base = 'given' AND (expires_at IS NULL OR expires_at > @now::timestamptz) AND grace_ends IS NULL AND purpose_version >= @below::int`,
	consent.StateSuperseded: `(base = 'superseded' OR (base = 'given' AND grace_ends IS NOT NULL AND (expires_at IS NULL OR expires_at > @now::timestamptz)))`,
	consent.StateExpired:    `(base = 'expired' OR (base = 'given' AND expires_at <= @now::timestamptz))`,
	consent.StateDeclined:   `base = 'declined'`,
	consent.StateWithdrawn:  `base = 'withdrawn'`,
	"":                      `true`,
}

// ListConsents pages rows for a purpose by visible state and flags, ordered by principal id; the
// cursor is the last principal id served. The filter's state selects one of statePredicates, so
// the SQL is assembled from fixed fragments and every value is a parameter. Served from the replica.
func (p *Postgres) ListConsents(ctx context.Context, f store.ListFilter, cursor string, limit int) ([]consent.Consent, string, time.Time, error) {
	pred, ok := statePredicates[f.State]
	if !ok {
		return nil, "", time.Time{}, fmt.Errorf("postgres: state %q is not listable", f.State)
	}
	sql := `SELECT ` + consentColumns + ` FROM consents WHERE purpose_id = @purpose AND principal_id > @cursor AND ` + pred +
		` AND (@pending::boolean IS NULL OR notice_pending = @pending) AND (@stale::boolean IS NULL OR stale_notice = @stale)
		ORDER BY principal_id LIMIT @limit`
	var (
		items []consent.Consent
		asOf  time.Time
	)
	err := readOnly(ctx, p.replica, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&asOf); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, sql, pgx.NamedArgs{"purpose": f.Purpose, "now": asOf, "below": f.SupersededBelow, "cursor": cursor,
			"pending": f.NoticePending, "stale": f.StaleNotice, "limit": limit})
		var err error
		items, err = pgx.CollectRows(rows, scanConsent)
		return err
	})
	if err != nil {
		return nil, "", time.Time{}, err
	}
	next := ""
	if len(items) == limit && limit > 0 {
		next = items[len(items)-1].Principal
	}
	return items, next, asOf, nil
}

func scanPrincipal(row pgx.CollectableRow) (*consent.Principal, error) {
	var (
		pr   consent.Principal
		lang *string
		head []byte
	)
	if err := row.Scan(&pr.ID, &pr.ChildOrWard, &lang, &pr.N, &head); err != nil {
		return nil, err
	}
	if lang != nil {
		pr.Lang = consent.Language(*lang)
	}
	pr.Head = hashOf(head)
	return &pr, nil
}

func scanConsent(row pgx.CollectableRow) (consent.Consent, error) {
	var (
		c                                      consent.Consent
		since, expires, reask, grace, reminded *time.Time
		noticeID, noticeLang                   *string
		noticeVersion                          *int
	)
	err := row.Scan(&c.Principal, &c.Purpose, &c.Base, &c.PurposeVersion, &c.EventID, &c.At, &since, &expires, &reask,
		&grace, &noticeID, &noticeVersion, &noticeLang, &c.StaleNotice, &c.NoticePending, &reminded, &c.Channel)
	if err != nil {
		return c, err
	}
	c.Since, c.ExpiresAt, c.ReaskAfter, c.GraceEnds, c.RemindedAt = timeOf(since), timeOf(expires), timeOf(reask), timeOf(grace), timeOf(reminded)
	if noticeID != nil {
		// The row pins the notice by id, version and language; its hash lives in the config version.
		c.Notice = &consent.NoticeRef{ID: consent.ID(*noticeID), Version: *noticeVersion, Language: consent.Language(*noticeLang)}
	}
	return c, nil
}
