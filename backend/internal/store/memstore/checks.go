package memstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/jcs"
	"github.com/lattiq/consent/backend/internal/store"
)

const (
	digestAtLayout = "2006-01-02T15:04:05.000000Z07:00"
	dayLayout      = "2006-01-02"
)

// LogChecks appends one record per result.
func (s *Store) LogChecks(_ context.Context, system consent.ID, at time.Time, results []consent.Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range results {
		s.checks = append(s.checks, store.CheckRecord{
			At: at, System: system, Principal: r.Principal, Purpose: r.Purpose, Valid: r.Valid, Reason: r.Reason,
		})
	}
	return nil
}

// ChecksOf pages one principal's records, newest first, inside [from, to] when set.
func (s *Store) ChecksOf(_ context.Context, principal string, from, to time.Time, cursor string, limit int) ([]store.CheckRecord, string, error) {
	offset := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return nil, "", fmt.Errorf("memstore: bad cursor %q", cursor)
		}
		offset = n
	}
	s.mu.RLock()
	var recs []store.CheckRecord
	for _, r := range s.checks {
		if r.Principal == principal && (from.IsZero() || !r.At.Before(from)) && (to.IsZero() || !r.At.After(to)) {
			recs = append(recs, r)
		}
	}
	s.mu.RUnlock()
	slices.SortStableFunc(recs, func(a, b store.CheckRecord) int { return b.At.Compare(a.At) })
	offset = min(offset, len(recs))
	recs = recs[offset:]
	n := capped(limit, len(recs))
	next := ""
	if n < len(recs) {
		next = strconv.Itoa(offset + n)
	}
	return recs[:n], next, nil
}

// DigestDay hashes the records of the UTC day containing day.
func (s *Store) DigestDay(_ context.Context, day time.Time) (store.Digest, error) {
	y, m, d := day.UTC().Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	s.mu.RLock()
	var recs []store.CheckRecord
	for _, r := range s.checks {
		if !r.At.Before(start) && r.At.Before(end) {
			recs = append(recs, r)
		}
	}
	s.mu.RUnlock()
	slices.SortFunc(recs, compareChecks)
	h := sha256.New()
	for _, r := range recs {
		doc, err := jcs.Marshal(digestRow(r))
		if err != nil {
			return store.Digest{}, err
		}
		h.Write(doc)
		h.Write([]byte("\n"))
	}
	return store.Digest{
		Day:       start.Format(dayLayout),
		Partition: "checks_" + start.Format("2006_01"),
		Count:     int64(len(recs)),
		Hash:      consent.Hash("sha256:" + hex.EncodeToString(h.Sum(nil))),
	}, nil
}

func digestRow(r store.CheckRecord) map[string]any {
	var reason any
	if !r.Valid {
		reason = string(r.Reason)
	}
	return map[string]any{
		"at":        r.At.UTC().Format(digestAtLayout),
		"system":    string(r.System),
		"principal": r.Principal,
		"purpose":   string(r.Purpose),
		"valid":     r.Valid,
		"reason":    reason,
	}
}

func compareChecks(a, b store.CheckRecord) int {
	if c := a.At.Compare(b.At); c != 0 {
		return c
	}
	if c := strings.Compare(string(a.System), string(b.System)); c != 0 {
		return c
	}
	if c := strings.Compare(a.Principal, b.Principal); c != 0 {
		return c
	}
	return strings.Compare(string(a.Purpose), string(b.Purpose))
}

// HasDigest reports whether the fiduciary chain holds a checks_digest event for day.
func (s *Store) HasDigest(_ context.Context, day time.Time) (bool, error) {
	want := day.UTC().Format(dayLayout)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, l := range s.chains[consent.FiduciaryChain] {
		if ev := s.events[l.id]; ev.Type == consent.ChecksDigest && ev.Day == want {
			return true, nil
		}
	}
	return false, nil
}
