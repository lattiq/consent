package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// farFuture stands in for an unbounded upper time bound.
var farFuture = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// LogChecks inserts one row per result as a single INSERT ... SELECT FROM unnest over six arrays,
// autocommitted; the caller sends the response only after it returns nil. Six array parameters
// carry any batch size, where a VALUES list would hit the 65,535 bind parameter limit at 50,000
// rows. It was measured against COPY and is faster up to several thousand rows, which covers
// every request; the README has the numbers. [design section 7, step 5]
func (p *Postgres) LogChecks(ctx context.Context, system consent.ID, at time.Time, results []consent.Result) error {
	if len(results) == 0 {
		return nil
	}
	n := len(results)
	principals, purposes, reasons, valids := make([]string, n), make([]string, n), make([]*string, n), make([]bool, n)
	for i, r := range results {
		principals[i], purposes[i], reasons[i], valids[i] = r.Principal, string(r.Purpose), nullString(string(r.Reason)), r.Valid
	}
	tag, err := p.primary.Exec(ctx, `INSERT INTO checks (at, system_id, principal_id, purpose_id, valid, reason)
		SELECT $1, $2, principal_id, purpose_id, valid, reason
		FROM unnest($3::text[], $4::text[], $5::boolean[], $6::text[]) AS r(principal_id, purpose_id, valid, reason)`,
		at, system, principals, purposes, valids, reasons)
	if err == nil && tag.RowsAffected() != int64(n) {
		return fmt.Errorf("postgres: logged %d of %d checks", tag.RowsAffected(), n)
	}
	return err
}

// ChecksOf pages one principal's checks newest first within [from, to], a zero bound meaning
// unbounded; the cursor is the (at, system, purpose) of the last row served. Served from the replica.
func (p *Postgres) ChecksOf(ctx context.Context, principal string, from, to time.Time, cursor string, limit int) ([]store.CheckRecord, string, error) {
	if to.IsZero() {
		to = farFuture
	}
	cur, err := parseCheckCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	rows, _ := p.replica.Query(ctx, `SELECT at, system_id, principal_id, purpose_id, valid, reason FROM checks
		WHERE principal_id = $1 AND at >= $2 AND at <= $3 AND ($4::timestamptz IS NULL OR (at, system_id, purpose_id) < ($4, $5::text, $6::text))
		ORDER BY at DESC, system_id DESC, purpose_id DESC LIMIT $7`,
		principal, from, to, cur.at, cur.system, cur.purpose, limit)
	items, err := pgx.CollectRows(rows, scanCheck)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) == limit && limit > 0 {
		last := items[len(items)-1]
		next = strings.Join([]string{last.At.UTC().Format(time.RFC3339Nano), string(last.System), string(last.Purpose)}, "|")
	}
	return items, next, nil
}

// checkCursor is the tuple of the last row served; a nil at is the first page.
type checkCursor struct {
	at              *time.Time
	system, purpose string
}

// parseCheckCursor decodes a cursor; "|" occurs in no id.
func parseCheckCursor(cursor string) (checkCursor, error) {
	if cursor == "" {
		return checkCursor{}, nil
	}
	parts := strings.SplitN(cursor, "|", 3)
	if len(parts) != 3 {
		return checkCursor{}, fmt.Errorf("postgres: malformed checks cursor")
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return checkCursor{}, fmt.Errorf("postgres: malformed checks cursor: %w", err)
	}
	return checkCursor{at: &at, system: parts[1], purpose: parts[2]}, nil
}

func scanCheck(row pgx.CollectableRow) (store.CheckRecord, error) {
	var (
		c      store.CheckRecord
		reason *string
	)
	err := row.Scan(&c.At, &c.System, &c.Principal, &c.Purpose, &c.Valid, &reason)
	if reason != nil {
		c.Reason = consent.Reason(*reason)
	}
	return c, err
}

// digestRow is one check in its hashed form. Field order is JCS key order and every string comes
// from a restricted character set (ids, enum reasons, a UTC timestamp), so encoding/json without
// HTML escaping emits exactly the RFC 8785 form. [design section 11]
type digestRow struct {
	At        string  `json:"at"`
	Principal string  `json:"principal"`
	Purpose   string  `json:"purpose"`
	Reason    *string `json:"reason"`
	System    string  `json:"system"`
	Valid     bool    `json:"valid"`
}

// digestAtFormat is UTC RFC 3339 with microseconds, independent of session time zone and stored precision.
const digestAtFormat = "2006-01-02T15:04:05.000000Z"

// DigestDay hashes the rows of the closed UTC day [day 00:00Z, day+1 00:00Z) ordered by
// (at, system, principal, purpose), each encoded as JCS({at, system, principal, purpose, valid, reason})
// followed by "\n". It streams from the replica; the partition is the monthly parent holding the day.
func (p *Postgres) DigestDay(ctx context.Context, day time.Time) (store.Digest, error) {
	start := time.Date(day.UTC().Year(), day.UTC().Month(), day.UTC().Day(), 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	d := store.Digest{Day: start.Format(time.DateOnly), Partition: checkPartition(start)}
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	enc.SetEscapeHTML(false)
	rows, _ := p.replica.Query(ctx, `SELECT at, system_id, principal_id, purpose_id, valid, reason FROM checks
		WHERE at >= $1 AND at < $2 ORDER BY at, system_id, principal_id, purpose_id`, start, end)
	_, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		c, err := scanCheck(row)
		if err != nil {
			return struct{}{}, err
		}
		d.Count++
		return struct{}{}, enc.Encode(digestRow{At: c.At.UTC().Format(digestAtFormat), Principal: c.Principal,
			Purpose: string(c.Purpose), Reason: nullString(string(c.Reason)), System: string(c.System), Valid: c.Valid})
	})
	if err != nil {
		return store.Digest{}, err
	}
	d.Hash = consent.Hash("sha256:" + hex.EncodeToString(sum.Sum(nil)))
	return d, nil
}

// HasDigest reports whether a checks_digest event for day exists on the fiduciary chain.
func (p *Postgres) HasDigest(ctx context.Context, day time.Time) (bool, error) {
	var has bool
	err := p.primary.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE principal_id = $1 AND type = $2 AND doc->>'day' = $3)`,
		consent.FiduciaryChain, consent.ChecksDigest, day.UTC().Format(time.DateOnly)).Scan(&has)
	return has, err
}

// checkPartition names the monthly parent holding t: checks_YYYY_MM in UTC.
func checkPartition(t time.Time) string {
	return "checks_" + t.UTC().Format("2006_01")
}
