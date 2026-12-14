package memstore

import (
	"context"
	"slices"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

type watcher struct {
	ch chan struct{}
}

func (s *Store) hasVersion(n int) bool {
	return slices.ContainsFunc(s.versions, func(v config.Version) bool { return v.Number == n })
}

func (s *Store) maxVersion() int {
	if len(s.versions) == 0 {
		return 0
	}
	return s.versions[len(s.versions)-1].Number
}

// addVersion stores v in Number order and wakes the watchers. The caller holds s.mu.
func (s *Store) addVersion(v config.Version) {
	s.versions = append(s.versions, v)
	slices.SortFunc(s.versions, func(a, b config.Version) int { return a.Number - b.Number })
	for _, w := range s.watchers {
		select {
		case w.ch <- struct{}{}:
		default:
		}
	}
}

// Publish stores v as version previous+1 together with its config_published event on the fiduciary chain.
func (s *Store) Publish(_ context.Context, previous int, v config.Version, ev consent.Event) (*config.Version, error) {
	l := s.principalLock(consent.FiduciaryChain)
	l.Lock()
	defer l.Unlock()
	locked, _ := s.lockedState(consent.FiduciaryChain)
	s.mu.RLock()
	current := s.maxVersion()
	s.mu.RUnlock()
	if current != previous {
		return nil, store.ErrConflict
	}
	ev = clone(ev)
	if ev.N == 0 {
		ev.N, ev.Prev = locked.N+1, locked.Head
	}
	v = clone(v)
	v.Number = previous + 1
	next := locked
	next.N = ev.N
	ws := &store.WriteSet{Events: []consent.Event{ev}, Principal: next, Config: &v}
	h, err := consent.EventHash(ev)
	if err != nil {
		return nil, err
	}
	ws.Principal.Head = &h
	if err := s.apply(consent.FiduciaryChain, locked, ws); err != nil {
		return nil, err
	}
	return &v, nil
}

// Version returns one published version.
func (s *Store) Version(_ context.Context, n int) (*config.Version, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, v := range s.versions {
		if v.Number == n {
			c := clone(v)
			return &c, nil
		}
	}
	return nil, store.ErrNotFound
}

// Versions returns every published version in Number order.
func (s *Store) Versions(context.Context) ([]config.Version, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.versions), nil
}

// Watch signals whenever a version is stored, until ctx is done.
func (s *Store) Watch(ctx context.Context) (<-chan struct{}, error) {
	w := &watcher{ch: make(chan struct{}, 1)}
	s.mu.Lock()
	s.watchers = append(s.watchers, w)
	s.mu.Unlock()
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.watchers = slices.DeleteFunc(s.watchers, func(x *watcher) bool { return x == w })
		close(w.ch)
	}()
	return w.ch, nil
}
