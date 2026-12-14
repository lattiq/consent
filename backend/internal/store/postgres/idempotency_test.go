package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/store"
)

func TestIdempotencyLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	h1, h2 := []byte("hash-1"), []byte("hash-2")

	stored, err := s.Begin(ctx, "crm", "k", h1)
	if err != nil || stored != nil {
		t.Fatalf("new key: %v %v", stored, err)
	}
	if _, err := s.Begin(ctx, "crm", "k", h1); !errors.Is(err, store.ErrInProgress) {
		t.Fatalf("duplicate in flight: %v", err)
	}
	if _, err := s.Begin(ctx, "crm", "k", h2); !errors.Is(err, store.ErrInProgress) {
		t.Fatalf("duplicate in flight, other hash: %v", err)
	}
	if stored, err := s.Begin(ctx, "other-scope", "k", h1); err != nil || stored != nil {
		t.Fatalf("same key, other scope: %v %v", stored, err)
	}

	must(t, s.Finish(ctx, "crm", "k", store.Stored{Status: 200, Body: []byte(`{"acked":1}`)}))
	stored, err = s.Begin(ctx, "crm", "k", h1)
	must(t, err)
	if stored == nil || stored.Status != 200 || !sameJSON(t, stored.Body, `{"acked":1}`) {
		t.Fatalf("replay: %+v", stored)
	}
	if _, err := s.Begin(ctx, "crm", "k", h2); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("finished, other hash: %v", err)
	}
	must(t, s.Abandon(ctx, "crm", "k")) // finished rows are kept
	if stored, err := s.Begin(ctx, "crm", "k", h1); err != nil || stored == nil {
		t.Fatalf("abandon touched a finished row: %v %v", stored, err)
	}

	// Abandon after a refusal frees the key.
	if stored, err := s.Begin(ctx, "crm", "r", h1); err != nil || stored != nil {
		t.Fatalf("begin r: %v %v", stored, err)
	}
	must(t, s.Abandon(ctx, "crm", "r"))
	if stored, err := s.Begin(ctx, "crm", "r", h2); err != nil || stored != nil {
		t.Fatalf("begin r after abandon: %v %v", stored, err)
	}

	// An in-flight row older than the reclaim window is taken over with the new hash. [design section 17]
	_, err = s.primary.Exec(ctx, `UPDATE idempotency SET at = now() - $1::interval - interval '1 second' WHERE key = 'r'`, store.IdempotencyReclaim)
	must(t, err)
	if stored, err := s.Begin(ctx, "crm", "r", h1); err != nil || stored != nil {
		t.Fatalf("reclaim: %v %v", stored, err)
	}
	var hash []byte
	var age time.Duration
	must(t, s.primary.QueryRow(ctx, `SELECT request_hash, now() - at FROM idempotency WHERE key = 'r'`).Scan(&hash, &age))
	if string(hash) != "hash-1" || age > time.Minute {
		t.Fatalf("reclaimed row hash %q age %v", hash, age)
	}
	if _, err := s.Begin(ctx, "crm", "r", h1); !errors.Is(err, store.ErrInProgress) {
		t.Fatalf("after reclaim: %v", err)
	}
	if err := s.Finish(ctx, "crm", "missing", store.Stored{Status: 200}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("finish missing: %v", err)
	}

	// Purge removes rows older than the TTL, 1000 per call.
	_, err = s.primary.Exec(ctx, `UPDATE idempotency SET at = now() - interval '25 hours' WHERE scope = 'crm'`)
	must(t, err)
	n, err := s.PurgeIdempotency(ctx, time.Now().Add(-24*time.Hour), 1)
	must(t, err)
	if n != 1 {
		t.Fatalf("purged %d with limit 1", n)
	}
	n, err = s.PurgeIdempotency(ctx, time.Now().Add(-24*time.Hour), 1000)
	must(t, err)
	if n != 1 {
		t.Fatalf("purged %d on the second pass", n)
	}
	if stored, err := s.Begin(ctx, "other-scope", "k", h1); !errors.Is(err, store.ErrInProgress) {
		t.Fatalf("young row purged: %v %v", stored, err)
	}
}
