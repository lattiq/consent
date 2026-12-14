package memstore

import (
	"bytes"
	"context"
	"time"

	"github.com/lattiq/consent/backend/internal/store"
)

type idemKey struct {
	scope, key string
}

// idemRow is in flight while status is zero.
type idemRow struct {
	hash   []byte
	status int
	body   []byte
	at     time.Time
}

// Begin claims an idempotency key or reports what happened to it before.
func (s *Store) Begin(_ context.Context, scope, key string, requestHash []byte) (*store.Stored, error) {
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	k := idemKey{scope, key}
	row, ok := s.idem[k]
	switch {
	case !ok, row.status == 0 && now.Sub(row.at) >= store.IdempotencyReclaim:
		s.idem[k] = idemRow{hash: bytes.Clone(requestHash), at: now}
		return nil, nil
	case row.status == 0:
		return nil, store.ErrInProgress
	case !bytes.Equal(row.hash, requestHash):
		return nil, store.ErrConflict
	}
	return &store.Stored{Status: row.status, Body: bytes.Clone(row.body)}, nil
}

// Finish stores the response on the key's row; ErrNotFound when there is none.
func (s *Store) Finish(_ context.Context, scope, key string, st store.Stored) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.idem[idemKey{scope, key}]; !ok {
		return store.ErrNotFound
	}
	s.finishLocked(scope, key, nil, st)
	return nil
}

// finishLocked sets status and body; hash seeds a row that does not exist yet. The caller holds s.mu.
func (s *Store) finishLocked(scope, key string, hash []byte, st store.Stored) {
	k := idemKey{scope, key}
	row, ok := s.idem[k]
	if !ok {
		row = idemRow{hash: bytes.Clone(hash), at: s.Now()}
	}
	row.status, row.body = st.Status, bytes.Clone(st.Body)
	s.idem[k] = row
}

// Abandon deletes the key's row so a retry can run.
func (s *Store) Abandon(_ context.Context, scope, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.idem, idemKey{scope, key})
	return nil
}

// PurgeIdempotency deletes up to limit rows older than before.
func (s *Store) PurgeIdempotency(_ context.Context, before time.Time, limit int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, row := range s.idem {
		if limit > 0 && n == limit {
			break
		}
		if row.at.Before(before) {
			delete(s.idem, k)
			n++
		}
	}
	return n, nil
}
