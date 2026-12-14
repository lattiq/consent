package memstore

import (
	"bytes"
	"context"
	"slices"
	"time"

	"github.com/lattiq/consent/backend/internal/store"
)

// APIKey returns the live key whose id and secret hash match.
func (s *Store) APIKey(_ context.Context, id string, secretHash []byte) (*store.APIKey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	k, ok := s.apiKeys[id]
	if !ok || !bytes.Equal(k.SecretHash, secretHash) || !k.RevokedAt.IsZero() {
		return nil, store.ErrNotFound
	}
	c := clone(k)
	return &c, nil
}

// CreateAPIKey stores k; ErrConflict when the id is taken.
func (s *Store) CreateAPIKey(_ context.Context, k store.APIKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.apiKeys[k.ID]; ok {
		return store.ErrConflict
	}
	s.apiKeys[k.ID] = clone(k)
	return nil
}

// RevokeAPIKey stamps RevokedAt with the current time.
func (s *Store) RevokeAPIKey(_ context.Context, id string) error {
	at := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.apiKeys[id]
	if !ok {
		return store.ErrNotFound
	}
	k.RevokedAt = at
	s.apiKeys[id] = k
	return nil
}

// SigningKeys returns every key in insertion order.
func (s *Store) SigningKeys(context.Context) ([]store.SigningKey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.signing), nil
}

// AddSigningKey stores k; ErrConflict when the kid is taken.
func (s *Store) AddSigningKey(_ context.Context, k store.SigningKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.signing, func(x store.SigningKey) bool { return x.KID == k.KID }) {
		return store.ErrConflict
	}
	s.signing = append(s.signing, clone(k))
	return nil
}

// RetireSigningKey sets retired_at on kid.
func (s *Store) RetireSigningKey(_ context.Context, kid string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.signing, func(x store.SigningKey) bool { return x.KID == kid })
	if i < 0 {
		return store.ErrNotFound
	}
	s.signing[i].RetiredAt = at
	return nil
}
