package memstore

import (
	"context"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// TryLead grants leadership to the first caller until it releases.
func (s *Store) TryLead(ctx context.Context) (context.Context, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leading {
		return nil, func() {}, nil
	}
	s.leading = true
	lease, cancel := context.WithCancel(ctx)
	return lease, func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.leading = false
	}, nil
}

func (s *Store) candidates(limit int, keep func(consent.Consent) bool) []consent.Consent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []consent.Consent
	for _, c := range s.allRows() {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out[:capped(limit, len(out))]
}

func given(c consent.Consent) bool { return c.Base == consent.BaseGiven }

// ExpiredCandidates returns given rows whose expiry has passed.
func (s *Store) ExpiredCandidates(_ context.Context, now time.Time, limit int) ([]consent.Consent, error) {
	return s.candidates(limit, func(c consent.Consent) bool {
		return given(c) && !c.ExpiresAt.IsZero() && !c.ExpiresAt.After(now)
	}), nil
}

// GraceEndedCandidates returns given rows whose grace window has ended.
func (s *Store) GraceEndedCandidates(_ context.Context, now time.Time, limit int) ([]consent.Consent, error) {
	return s.candidates(limit, func(c consent.Consent) bool {
		return given(c) && !c.GraceEnds.IsZero() && !c.GraceEnds.After(now)
	}), nil
}

// ReminderCandidates returns given rows not yet reminded that are superseded or expire by before.
func (s *Store) ReminderCandidates(_ context.Context, before time.Time, limit int) ([]consent.Consent, error) {
	return s.candidates(limit, func(c consent.Consent) bool {
		expiring := !c.ExpiresAt.IsZero() && !c.ExpiresAt.After(before)
		return given(c) && c.RemindedAt.IsZero() && (!c.GraceEnds.IsZero() || expiring)
	}), nil
}

// StampGrace sets grace_ends on given rows of purpose older than version below.
func (s *Store) StampGrace(_ context.Context, purpose consent.ID, below int, graceEnds time.Time, limit int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.allRows() {
		if limit > 0 && n == limit {
			break
		}
		if given(c) && c.Purpose == purpose && c.PurposeVersion < below && c.GraceEnds.IsZero() {
			c.GraceEnds = graceEnds
			s.putConsent(c)
			n++
		}
	}
	return n, nil
}

// noHistory reports no supersession, so ComputeStats derives states from stored columns alone.
type noHistory struct{}

func (noHistory) SupersededAt(consent.ID, int) (time.Time, bool) { return time.Time{}, false }

// ComputeStats builds the snapshot and keeps it as the latest. States are derived without config
// history, so a given row superseded only by a newer purpose version still counts as active.
func (s *Store) ComputeStats(_ context.Context, now time.Time, purposes []consent.Purpose, systems []consent.ID, pol consent.Policy, _ store.Supersession) (*store.Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := map[consent.ID][]consent.Consent{}
	for _, c := range s.allRows() {
		rows[c.Purpose] = append(rows[c.Purpose], c)
	}
	st := &store.Stats{
		AsOf:           now,
		ConfigVersion:  s.maxVersion(),
		Purposes:       map[consent.ID]store.PurposeStats{},
		Channels30d:    s.channels(now.AddDate(0, 0, -30), now),
		Unacknowledged: map[consent.ID]int64{},
	}
	for _, p := range purposes {
		st.Purposes[p.ID] = purposeStats(rows[p.ID], p.ReminderDays(pol), pol, now)
	}
	for _, system := range systems {
		st.Unacknowledged[system] = 0
	}
	for k := range s.pending {
		if _, ok := st.Unacknowledged[k.system]; ok {
			st.Unacknowledged[k.system]++
		}
	}
	s.stats = clone(st)
	return st, nil
}

func purposeStats(rows []consent.Consent, reminderDays int, pol consent.Policy, now time.Time) store.PurposeStats {
	ps := store.PurposeStats{ByState: map[consent.State]int64{}}
	horizon := now.AddDate(0, 0, reminderDays)
	for _, c := range rows {
		state := consent.Derive(&c, pol, noHistory{}, now).State
		ps.ByState[state]++
		if c.StaleNotice {
			ps.StaleNotice++
		}
		if c.NoticePending {
			ps.NoticePending++
		}
		if state == consent.StateSuperseded {
			ps.NeedsReconsent++
		}
		if given(c) && c.ExpiresAt.After(now) && !c.ExpiresAt.After(horizon) {
			ps.ExpiringWithinReminder++
		}
	}
	return ps
}

// channels counts consent events in [from, to] by channel and type. The caller holds s.mu.
func (s *Store) channels(from, to time.Time) map[consent.Channel]map[consent.EventType]int64 {
	out := map[consent.Channel]map[consent.EventType]int64{}
	for _, ev := range s.events {
		if !ev.Type.IsConsent() || ev.At.Before(from) || ev.At.After(to) {
			continue
		}
		if out[ev.Channel] == nil {
			out[ev.Channel] = map[consent.EventType]int64{}
		}
		out[ev.Channel][ev.Type]++
	}
	return out
}

// LatestStats returns the newest snapshot.
func (s *Store) LatestStats(context.Context) (*store.Stats, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.stats == nil {
		return nil, store.ErrNotFound
	}
	c := clone(*s.stats)
	return &c, nil
}

// EnsureCheckPartition does nothing: the fake keeps checks in one slice.
func (s *Store) EnsureCheckPartition(context.Context, time.Time) error { return nil }
