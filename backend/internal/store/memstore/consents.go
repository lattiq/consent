package memstore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// Principal returns nil, nil when the principal has no row.
func (s *Store) Principal(_ context.Context, id string) (*consent.Principal, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.principals[id]
	if !ok {
		return nil, nil
	}
	c := clone(p)
	return &c, nil
}

// Snapshot returns the principals among ids and the rows for ids x purposes.
func (s *Store) Snapshot(_ context.Context, ids []string, purposes []consent.ID) (map[string]*consent.Principal, []consent.Consent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ps := map[string]*consent.Principal{}
	var rows []consent.Consent
	for _, id := range ids {
		if p, ok := s.principals[id]; ok {
			c := clone(p)
			ps[id] = &c
		}
		for _, purpose := range purposes {
			if c, ok := s.consents[id][purpose]; ok {
				rows = append(rows, clone(c))
			}
		}
	}
	return ps, rows, nil
}

// ConsentsOf returns every row for one principal.
func (s *Store) ConsentsOf(_ context.Context, principal string) ([]consent.Consent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rowsOf(principal), nil
}

// ListConsents pages rows of f.Purpose by principal id.
func (s *Store) ListConsents(_ context.Context, f store.ListFilter, cursor string, limit int) ([]consent.Consent, string, time.Time, error) {
	now := s.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	var rows []consent.Consent
	for _, c := range s.allRows() {
		if c.Purpose == f.Purpose && c.Principal > cursor && listed(c, f, now) {
			rows = append(rows, c)
		}
	}
	n := capped(limit, len(rows))
	next := ""
	if n < len(rows) {
		next = rows[n-1].Principal
	}
	return rows[:n], next, now, nil
}

// listed applies the state-to-predicate table of design section 6 and the flag filters.
func listed(c consent.Consent, f store.ListFilter, now time.Time) bool {
	if f.NoticePending != nil && c.NoticePending != *f.NoticePending {
		return false
	}
	if f.StaleNotice != nil && c.StaleNotice != *f.StaleNotice {
		return false
	}
	live := c.ExpiresAt.IsZero() || c.ExpiresAt.After(now)
	given := c.Base == consent.BaseGiven
	switch f.State {
	case "":
		return true
	case consent.Active:
		return given && live && c.GraceEnds.IsZero() && c.PurposeVersion >= f.SupersededBelow
	case consent.StateSuperseded:
		return c.Base == consent.BaseSuperseded || (given && !c.GraceEnds.IsZero() && live)
	case consent.StateExpired:
		return c.Base == consent.BaseExpired || (given && !live)
	case consent.StateDeclined:
		return c.Base == consent.BaseDeclined
	case consent.StateWithdrawn:
		return c.Base == consent.BaseWithdrawn
	}
	return false
}

// rowsOf copies one principal's rows in purpose order. The caller holds s.mu.
func (s *Store) rowsOf(id string) []consent.Consent {
	rows := make([]consent.Consent, 0, len(s.consents[id]))
	for _, c := range s.consents[id] {
		rows = append(rows, clone(c))
	}
	slices.SortFunc(rows, func(a, b consent.Consent) int { return strings.Compare(string(a.Purpose), string(b.Purpose)) })
	return rows
}

// allRows copies every row in (principal, purpose) order. The caller holds s.mu.
func (s *Store) allRows() []consent.Consent {
	var rows []consent.Consent
	for id := range s.consents {
		rows = append(rows, s.rowsOf(id)...)
	}
	slices.SortFunc(rows, func(a, b consent.Consent) int {
		if c := strings.Compare(a.Principal, b.Principal); c != 0 {
			return c
		}
		return strings.Compare(string(a.Purpose), string(b.Purpose))
	})
	return rows
}
