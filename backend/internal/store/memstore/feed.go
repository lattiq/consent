package memstore

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

type queued struct {
	id string
	at time.Time
}

type feedRow struct {
	seq      int64
	eventID  string
	purpose  consent.ID
	typ      consent.EventType
	toSystem consent.ID
	at       time.Time
}

type ackKey struct {
	system consent.ID
	event  string
}

type pendingAck struct {
	seq int64
	at  time.Time
}

type cursor struct {
	n  int64
	at time.Time
}

// Sequence drains the unsequenced queue into the feed in (at, event id) order.
func (s *Store) Sequence(_ context.Context, limit int, systemsByPurpose map[consent.ID][]consent.ID) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slices.SortFunc(s.queue, func(a, b queued) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	n := capped(limit, len(s.queue))
	seq := s.head()
	for _, q := range s.queue[:n] {
		seq++
		s.sequence(seq, s.events[q.id], systemsByPurpose)
	}
	s.queue = slices.Clone(s.queue[n:])
	return n, nil
}

func (s *Store) sequence(seq int64, ev consent.Event, systemsByPurpose map[consent.ID][]consent.ID) {
	row := feedRow{seq: seq, eventID: ev.ID, purpose: ev.Purpose, typ: ev.Type, at: ev.At}
	if ev.Type == consent.Message {
		row.purpose, row.toSystem = "", ev.ToSystem
	}
	s.feed = append(s.feed, row)
	if !ev.Type.IsStop() {
		return
	}
	for _, system := range systemsByPurpose[ev.Purpose] {
		s.pending[ackKey{system, ev.ID}] = pendingAck{seq: seq, at: ev.At}
	}
}

func (s *Store) head() int64 {
	if len(s.feed) == 0 {
		return 0
	}
	return s.feed[len(s.feed)-1].seq
}

// Read returns the matching events in the window (cursor, cursor+FeedWindow].
func (s *Store) Read(_ context.Context, cursor int64, limit int, f store.FeedFilter) ([]consent.Sequenced, int64, int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	head, hi := s.head(), cursor+store.FeedWindow
	var items []consent.Sequenced
	start := sort.Search(len(s.feed), func(i int) bool { return s.feed[i].seq > cursor })
	for _, r := range s.feed[start:] {
		if r.seq > hi || (limit > 0 && len(items) == limit) {
			break
		}
		if visible(r, f) {
			items = append(items, consent.Sequenced{Seq: r.seq, Event: clone(s.events[r.eventID])})
		}
	}
	next := min(head, hi)
	if limit > 0 && len(items) == limit {
		next = items[limit-1].Seq
	}
	return items, next, head, nil
}

func visible(r feedRow, f store.FeedFilter) bool {
	switch r.typ {
	case consent.ConfigPublished:
		return true
	case consent.Message:
		return r.toSystem == f.ToSystem
	}
	return r.purpose != "" && slices.Contains(f.Purposes, r.purpose)
}

// Touch records the cursor served to a system.
func (s *Store) Touch(_ context.Context, system consent.ID, n int64) error {
	at := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors[system] = cursor{n: n, at: at}
	return nil
}

// Ack records acknowledgements and returns the ids that were neither pending nor acknowledged.
func (s *Store) Ack(_ context.Context, system consent.ID, events []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rejected []string
	for _, id := range events {
		k := ackKey{system, id}
		if _, ok := s.pending[k]; ok {
			delete(s.pending, k)
			s.acked[k] = true
		} else if !s.acked[k] {
			rejected = append(rejected, id)
		}
	}
	return rejected, nil
}

// Systems reports cursor, lag and unacknowledged counts for each listed system.
func (s *Store) Systems(_ context.Context, systems []consent.ID, overdue time.Duration) ([]store.SystemStatus, int64, error) {
	cutoff := s.Now().Add(-overdue)
	s.mu.RLock()
	defer s.mu.RUnlock()
	head := s.head()
	out := make([]store.SystemStatus, len(systems))
	for i, system := range systems {
		st := store.SystemStatus{System: system, Lag: head}
		if c, ok := s.cursors[system]; ok {
			n := c.n
			st.Cursor, st.LastReadAt, st.Lag = &n, c.at, head-n
		}
		for k, p := range s.pending {
			if k.system != system {
				continue
			}
			st.Unacked++
			if p.at.Before(cutoff) {
				st.UnackedOverdue++
			}
			if st.OldestUnacked.IsZero() || p.at.Before(st.OldestUnacked) {
				st.OldestUnacked = p.at
			}
		}
		out[i] = st
	}
	return out, head, nil
}
