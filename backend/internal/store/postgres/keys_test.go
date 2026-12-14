package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/store"
)

func TestAPIKeys(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	k := store.APIKey{ID: "abc", System: "crm", SecretHash: []byte("secret-hash"), Scopes: []string{"check", "feed"}}
	must(t, s.CreateAPIKey(ctx, k))
	if err := s.CreateAPIKey(ctx, k); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate id: %v", err)
	}
	got, err := s.APIKey(ctx, "abc", []byte("secret-hash"))
	must(t, err)
	if got.System != "crm" || len(got.Scopes) != 2 || got.CreatedAt.IsZero() || !got.RevokedAt.IsZero() {
		t.Fatalf("key: %+v", got)
	}
	if _, err := s.APIKey(ctx, "abc", []byte("wrong")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("wrong secret: %v", err)
	}
	if _, err := s.APIKey(ctx, "nope", []byte("secret-hash")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	must(t, s.RevokeAPIKey(ctx, "abc"))
	if _, err := s.APIKey(ctx, "abc", []byte("secret-hash")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoked: %v", err)
	}
	if err := s.RevokeAPIKey(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoke unknown: %v", err)
	}
}

func TestSigningKeys(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	must(t, s.AddSigningKey(ctx, store.SigningKey{KID: "k1", PublicKey: make([]byte, 32), CreatedAt: created}))
	must(t, s.AddSigningKey(ctx, store.SigningKey{KID: "k2", PublicKey: make([]byte, 32)}))
	if err := s.AddSigningKey(ctx, store.SigningKey{KID: "k1", PublicKey: make([]byte, 32)}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate kid: %v", err)
	}
	retired := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	must(t, s.RetireSigningKey(ctx, "k1", retired))
	must(t, s.RetireSigningKey(ctx, "k1", retired.AddDate(1, 0, 0))) // keeps the first retirement
	if err := s.RetireSigningKey(ctx, "k9", retired); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retire unknown: %v", err)
	}
	keys, err := s.SigningKeys(ctx)
	must(t, err)
	if len(keys) != 2 || keys[0].KID != "k1" || !keys[0].CreatedAt.Equal(created) || !keys[0].RetiredAt.Equal(retired) ||
		keys[1].KID != "k2" || keys[1].CreatedAt.IsZero() || !keys[1].RetiredAt.IsZero() || len(keys[1].PublicKey) != 32 {
		t.Fatalf("keys: %+v", keys)
	}
}
