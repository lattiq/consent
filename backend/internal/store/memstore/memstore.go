// Package memstore is an in-memory store.Store for tests. It reproduces the
// behaviour the engine relies on from Postgres: per-principal serialised
// appends with chain verification, the feed sequencer, idempotency states and
// the job queries. Every value that crosses the API is a deep copy. A limit of
// zero or less means no limit.
package memstore

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// ErrChain is returned by Append when the write set does not extend the locked chain.
var ErrChain = errors.New("memstore: write set does not continue the chain")

var _ store.Store = (*Store)(nil)

// Store is the in-memory implementation. Set Now to control the clock.
type Store struct {
	Now func() time.Time

	mu         sync.RWMutex
	locks      map[string]*sync.Mutex
	principals map[string]consent.Principal
	consents   map[string]map[consent.ID]consent.Consent
	chains     map[string][]link
	events     map[string]consent.Event
	queue      []queued
	feed       []feedRow
	pending    map[ackKey]pendingAck
	acked      map[ackKey]bool
	cursors    map[consent.ID]cursor
	checks     []store.CheckRecord
	versions   []config.Version
	watchers   []*watcher
	apiKeys    map[string]store.APIKey
	signing    []store.SigningKey
	idem       map[idemKey]idemRow
	leading    bool
	stats      *store.Stats
}

// link is one chain position: the event id and its hash.
type link struct {
	id   string
	hash consent.Hash
}

// New returns an empty store whose clock is time.Now.
func New() *Store {
	return &Store{
		Now:        time.Now,
		locks:      map[string]*sync.Mutex{},
		principals: map[string]consent.Principal{},
		consents:   map[string]map[consent.ID]consent.Consent{},
		chains:     map[string][]link{},
		events:     map[string]consent.Event{},
		pending:    map[ackKey]pendingAck{},
		acked:      map[ackKey]bool{},
		cursors:    map[consent.ID]cursor{},
		apiKeys:    map[string]store.APIKey{},
		idem:       map[idemKey]idemRow{},
	}
}

// Ping always succeeds.
func (s *Store) Ping(context.Context) error { return nil }

// Close does nothing.
func (s *Store) Close() {}

// Append serialises writers per principal and commits what fn returns.
func (s *Store) Append(_ context.Context, principal string, fn store.AppendFunc) error {
	l := s.principalLock(principal)
	l.Lock()
	defer l.Unlock()
	locked, rows := s.lockedState(principal)
	given := clone(locked)
	ws, err := fn(&given, rows)
	if err != nil || ws == nil {
		return err
	}
	return s.apply(principal, locked, ws)
}

func (s *Store) principalLock(id string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[id]
	if !ok {
		l = new(sync.Mutex)
		s.locks[id] = l
	}
	return l
}

func (s *Store) lockedState(id string) (consent.Principal, []consent.Consent) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.principals[id]
	if !ok {
		p = consent.Principal{ID: id}
	}
	return clone(p), s.rowsOf(id)
}

func (s *Store) apply(id string, locked consent.Principal, ws *store.WriteSet) error {
	links, err := extend(id, locked, ws)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(id, ws, links)
}

// extend verifies that ws continues the chain after locked and returns the hash of each new event.
func extend(id string, locked consent.Principal, ws *store.WriteSet) ([]link, error) {
	head := locked.Head
	links := make([]link, 0, len(ws.Events))
	for i := range ws.Events {
		ev := &ws.Events[i]
		if ev.Principal != id || ev.N != locked.N+int64(i)+1 || !consent.SameHash(ev.Prev, head) {
			return nil, ErrChain
		}
		h, err := consent.EventHash(*ev)
		if err != nil {
			return nil, err
		}
		links = append(links, link{id: ev.ID, hash: h})
		head = &h
	}
	if ws.Principal.N != locked.N+int64(len(ws.Events)) || !consent.SameHash(ws.Principal.Head, head) {
		return nil, ErrChain
	}
	return links, nil
}

// write commits a verified write set. The caller holds s.mu.
func (s *Store) write(id string, ws *store.WriteSet, links []link) error {
	if ws.Config != nil && s.hasVersion(ws.Config.Number) {
		return store.ErrConflict
	}
	for i := range ws.Events {
		ev := clone(ws.Events[i])
		s.events[ev.ID] = ev
		s.chains[id] = append(s.chains[id], links[i])
		s.queue = append(s.queue, queued{id: ev.ID, at: ev.At})
	}
	for _, c := range ws.Upserts {
		s.putConsent(clone(c))
	}
	p := clone(ws.Principal)
	p.ID = id
	s.principals[id] = p
	if f := ws.Idempotency; f != nil {
		s.finishLocked(f.Scope, f.Key, f.RequestHash, store.Stored{Status: f.Status, Body: f.Body})
	}
	if ws.Config != nil {
		s.addVersion(clone(*ws.Config))
	}
	return nil
}

func (s *Store) putConsent(c consent.Consent) {
	rows, ok := s.consents[c.Principal]
	if !ok {
		rows = map[consent.ID]consent.Consent{}
		s.consents[c.Principal] = rows
	}
	rows[c.Purpose] = c
}

// Events pages a principal's events in chain order.
func (s *Store) Events(_ context.Context, principal string, after int64, limit int) ([]consent.Event, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	links := s.chains[principal]
	start := int(min(max(after, 0), int64(len(links))))
	links = links[start:]
	links = links[:capped(limit, len(links))]
	out := make([]consent.Event, len(links))
	for i, l := range links {
		out[i] = clone(s.events[l.id])
	}
	return out, nil
}

// AllEvents returns the whole chain.
func (s *Store) AllEvents(ctx context.Context, principal string) ([]consent.Event, error) {
	return s.Events(ctx, principal, 0, 0)
}

func capped(limit, n int) int {
	if limit <= 0 {
		return n
	}
	return min(limit, n)
}
