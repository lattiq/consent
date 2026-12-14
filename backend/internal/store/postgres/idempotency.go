package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/store"
)

// Begin autocommits an in-flight row. One statement inserts a new key or takes over an in-flight
// row older than IdempotencyReclaim; when it returns nothing the key is held, and a second read
// tells a finished row (replay or ErrConflict on a different hash) from a live one (ErrInProgress).
// [design section 7, step 0, and section 22.20]
func (p *Postgres) Begin(ctx context.Context, scope, key string, requestHash []byte) (*store.Stored, error) {
	tag, err := p.primary.Exec(ctx, `INSERT INTO idempotency (scope, key, request_hash) VALUES ($1, $2, $3)
		ON CONFLICT (scope, key) DO UPDATE SET request_hash = excluded.request_hash, status = NULL, response = NULL, at = now()
		WHERE idempotency.status IS NULL AND idempotency.at < now() - $4::interval`,
		scope, key, requestHash, store.IdempotencyReclaim)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 1 {
		return nil, nil
	}
	var (
		storedHash []byte
		status     *int
		body       []byte
	)
	err = p.primary.QueryRow(ctx, `SELECT request_hash, status, response FROM idempotency WHERE scope = $1 AND key = $2`, scope, key).
		Scan(&storedHash, &status, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		// Abandoned between the two statements; the next attempt owns it.
		return nil, store.ErrInProgress
	}
	if err != nil {
		return nil, err
	}
	switch {
	case status == nil:
		return nil, store.ErrInProgress
	case !bytes.Equal(storedHash, requestHash):
		return nil, store.ErrConflict
	}
	return &store.Stored{Status: *status, Body: body}, nil
}

// Finish stores the response on the in-flight row for writes that do not go through Append.
func (p *Postgres) Finish(ctx context.Context, scope, key string, s store.Stored) error {
	tag, err := p.primary.Exec(ctx, `UPDATE idempotency SET status = $3, response = $4 WHERE scope = $1 AND key = $2`,
		scope, key, s.Status, json.RawMessage(s.Body))
	if err == nil && tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return err
}

// Abandon deletes the in-flight row after a failed or refused request so a retry can run. A
// finished row is left alone.
func (p *Postgres) Abandon(ctx context.Context, scope, key string) error {
	_, err := p.primary.Exec(ctx, `DELETE FROM idempotency WHERE scope = $1 AND key = $2 AND status IS NULL`, scope, key)
	return err
}
