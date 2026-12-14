package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/store"
)

// APIKey returns the key whose id and secret hash match; ErrNotFound otherwise, including revoked.
// The secret hash is compared in the database so a wrong secret and a missing id are the same miss.
// [design section 13]
func (p *Postgres) APIKey(ctx context.Context, id string, secretHash []byte) (*store.APIKey, error) {
	rows, _ := p.primary.Query(ctx, `SELECT id, system_id, secret, scopes, created_at, revoked_at FROM api_keys
		WHERE id = $1 AND secret = $2 AND revoked_at IS NULL`, id, secretHash)
	k, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (store.APIKey, error) {
		var (
			k       store.APIKey
			revoked *time.Time
		)
		err := row.Scan(&k.ID, &k.System, &k.SecretHash, &k.Scopes, &k.CreatedAt, &revoked)
		k.RevokedAt = timeOf(revoked)
		return k, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &k, nil
}

// CreateAPIKey stores a key; a reused id is ErrConflict.
func (p *Postgres) CreateAPIKey(ctx context.Context, k store.APIKey) error {
	_, err := p.primary.Exec(ctx, `INSERT INTO api_keys (id, system_id, secret, scopes, created_at) VALUES ($1, $2, $3, $4, coalesce($5, now()))`,
		k.ID, k.System, k.SecretHash, k.Scopes, nullTime(k.CreatedAt))
	if isUniqueViolation(err) {
		return store.ErrConflict
	}
	return err
}

// RevokeAPIKey sets revoked_at now; ErrNotFound for an unknown id. Revoking twice keeps the first time.
func (p *Postgres) RevokeAPIKey(ctx context.Context, id string) error {
	tag, err := p.primary.Exec(ctx, `UPDATE api_keys SET revoked_at = coalesce(revoked_at, now()) WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return err
}

// SigningKeys returns every public key, oldest first, retired ones included: a verifier needs them
// for documents dated inside their window. [design section 11]
func (p *Postgres) SigningKeys(ctx context.Context) ([]store.SigningKey, error) {
	rows, _ := p.primary.Query(ctx, `SELECT kid, public_key, created_at, retired_at FROM signing_keys ORDER BY created_at, kid`)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.SigningKey, error) {
		var (
			k       store.SigningKey
			retired *time.Time
		)
		err := row.Scan(&k.KID, &k.PublicKey, &k.CreatedAt, &retired)
		k.RetiredAt = timeOf(retired)
		return k, err
	})
}

// AddSigningKey stores a public key; a reused kid is ErrConflict.
func (p *Postgres) AddSigningKey(ctx context.Context, k store.SigningKey) error {
	_, err := p.primary.Exec(ctx, `INSERT INTO signing_keys (kid, public_key, created_at) VALUES ($1, $2, coalesce($3, now()))`,
		k.KID, k.PublicKey, nullTime(k.CreatedAt))
	if isUniqueViolation(err) {
		return store.ErrConflict
	}
	return err
}

// RetireSigningKey sets retired_at; documents dated at or after it no longer verify under kid.
// ErrNotFound for an unknown kid; a key already retired keeps its first retirement.
func (p *Postgres) RetireSigningKey(ctx context.Context, kid string, at time.Time) error {
	tag, err := p.primary.Exec(ctx, `UPDATE signing_keys SET retired_at = coalesce(retired_at, $2) WHERE kid = $1`, kid, at)
	if err == nil && tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return err
}
