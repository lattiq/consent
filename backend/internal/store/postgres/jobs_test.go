package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// seedRows writes given rows on marketing: p1 expired, p2 expiring soon, p3 until-withdrawn at
// version 1, p4 at version 2 with grace stamped, p5 declined, p6 imported pending notice.
func seedRows(t *testing.T, s *Postgres, now time.Time) {
	t.Helper()
	row := func(principal string, mutate func(c *consent.Consent)) {
		appendEvent(t, s, principal, eventOf(consent.Given, "marketing"), func() consent.Consent {
			c := given(principal, "marketing", "", now.Add(-48*time.Hour), 0)
			mutate(&c)
			return c
		}())
	}
	row("p1", func(c *consent.Consent) { c.ExpiresAt = now.Add(-time.Hour) })
	row("p2", func(c *consent.Consent) { c.ExpiresAt = now.Add(3 * 24 * time.Hour) })
	row("p3", func(c *consent.Consent) {})
	row("p4", func(c *consent.Consent) { c.PurposeVersion = 2; c.GraceEnds = now.Add(-time.Minute) })
	row("p5", func(c *consent.Consent) { c.Base = consent.BaseDeclined; c.ReaskAfter = now.Add(30 * 24 * time.Hour) })
	row("p6", func(c *consent.Consent) { c.NoticePending = true; c.StaleNotice = true })
}

type supersededBelow map[consent.ID]int

func (s supersededBelow) SupersededBelow(id consent.ID) int { return s[id] }

func principals(rows []consent.Consent) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Principal)
	}
	return out
}

func TestJobCandidatesAndStampGrace(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Now().Truncate(time.Microsecond)
	seedRows(t, s, now)

	expired, err := s.ExpiredCandidates(ctx, now, 10)
	must(t, err)
	if p := principals(expired); len(p) != 1 || p[0] != "p1" {
		t.Fatalf("expired: %v", p)
	}
	ended, err := s.GraceEndedCandidates(ctx, now, 10)
	must(t, err)
	if p := principals(ended); len(p) != 1 || p[0] != "p4" {
		t.Fatalf("grace ended: %v", p)
	}
	reminders, err := s.ReminderCandidates(ctx, now.AddDate(0, 0, 7), 10)
	must(t, err)
	if p := slices.Sorted(slices.Values(principals(reminders))); !slices.Equal(p, []string{"p1", "p2", "p4"}) {
		t.Fatalf("reminders: %v", p)
	}

	// Version 3 needs re-consent: every given row below it with no grace window gets one.
	graceEnds := now.Add(14 * 24 * time.Hour)
	n, err := s.StampGrace(ctx, "marketing", 3, graceEnds, 2)
	must(t, err)
	if n != 2 {
		t.Fatalf("stamped %d with limit 2", n)
	}
	n, err = s.StampGrace(ctx, "marketing", 3, graceEnds, 1000)
	must(t, err)
	if n != 2 {
		t.Fatalf("stamped %d on the second pass", n)
	}
	n, err = s.StampGrace(ctx, "marketing", 3, graceEnds, 1000)
	must(t, err)
	if n != 0 {
		t.Fatalf("third pass stamped %d", n)
	}
	rows, err := s.ConsentsOf(ctx, "p3")
	must(t, err)
	if !rows[0].GraceEnds.Equal(graceEnds) {
		t.Fatalf("p3 grace_ends %v", rows[0].GraceEnds)
	}
	rows, err = s.ConsentsOf(ctx, "p4")
	must(t, err)
	if !rows[0].GraceEnds.Equal(now.Add(-time.Minute)) {
		t.Fatalf("p4's running window was moved to %v", rows[0].GraceEnds)
	}
	rows, err = s.ConsentsOf(ctx, "p5")
	must(t, err)
	if !rows[0].GraceEnds.IsZero() {
		t.Fatalf("declined row stamped: %v", rows[0].GraceEnds)
	}
}

func TestStatsAndPartitions(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Now().Truncate(time.Microsecond)
	seedRows(t, s, now)
	appendEvent(t, s, "p1", eventOf(consent.Withdrawn, "marketing"))
	if _, err := s.Sequence(ctx, 100, map[consent.ID][]consent.ID{"marketing": {"crm"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LatestStats(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("before first stats: %v", err)
	}
	reminder := 7
	purposes := []consent.Purpose{
		{ID: "marketing", Version: 3, NeedsReconsent: true, ExpiryReminderDays: &reminder},
		{ID: "analytics", Version: 1},
	}
	st, err := s.ComputeStats(ctx, now, purposes, []consent.ID{"crm", "sms"}, consent.Policy{ExpiryReminderDays: 30}, supersededBelow{"marketing": 3})
	must(t, err)
	// Version 3 needs re-consent: p2, p3 and p6 at version 1 are superseded though not yet stamped; p4 is stamped.
	m := st.Purposes["marketing"]
	want := map[consent.State]int64{consent.Active: 0, consent.StateSuperseded: 4, consent.StateExpired: 1, consent.StateDeclined: 1, consent.StateWithdrawn: 0}
	for state, n := range want {
		if m.ByState[state] != n {
			t.Errorf("marketing %s: %d, want %d", state, m.ByState[state], n)
		}
	}
	if m.StaleNotice != 1 || m.NoticePending != 1 || m.ExpiringWithinReminder != 1 || m.NeedsReconsent != 0 {
		t.Errorf("marketing flags: %+v", m)
	}
	if a := st.Purposes["analytics"]; a.ByState[consent.Active] != 0 || a.NoticePending != 0 {
		t.Errorf("analytics: %+v", a)
	}
	if st.Channels30d["web"][consent.Given] != 6 || st.Channels30d["web"][consent.Withdrawn] != 1 {
		t.Errorf("channels: %+v", st.Channels30d)
	}
	if st.Unacknowledged["crm"] != 1 || st.Unacknowledged["sms"] != 0 {
		t.Errorf("unacknowledged: %+v", st.Unacknowledged)
	}
	latest, err := s.LatestStats(ctx)
	must(t, err)
	if !latest.AsOf.Equal(now) || latest.Purposes["marketing"].ByState[consent.StateSuperseded] != 4 {
		t.Fatalf("latest: %+v", latest)
	}

	month := time.Date(2031, 3, 15, 0, 0, 0, 0, time.UTC)
	must(t, s.EnsureCheckPartition(ctx, month))
	must(t, s.EnsureCheckPartition(ctx, month))
	var leaves int
	must(t, s.primary.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'checks_2031_03'::regclass`).Scan(&leaves))
	if leaves != CheckLeaves {
		t.Fatalf("checks_2031_03 has %d leaves", leaves)
	}
	must(t, s.LogChecks(ctx, "crm", month, []consent.Result{{Principal: "p1", Purpose: "marketing", Valid: true}}))
	var inLeaf int
	must(t, s.primary.QueryRow(ctx, `SELECT count(*) FROM checks_2031_03`).Scan(&inLeaf))
	if inLeaf != 1 {
		t.Fatalf("row not routed to the new partition")
	}
	if err := s.LogChecks(ctx, "crm", month.AddDate(0, 1, 0), []consent.Result{{Principal: "p1", Purpose: "marketing", Valid: true}}); err == nil {
		t.Fatal("a check logged into a month with no partition")
	}
}

func TestTryLead(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	held, release, err := s.TryLead(ctx)
	must(t, err)
	if held == nil {
		t.Fatal("first lead not held")
	}
	other := New(newPool(t, dbName(t, s)), nil)
	again, _, err := other.TryLead(ctx)
	must(t, err)
	if again != nil {
		t.Fatal("second instance also leads")
	}
	release()
	again, release2, err := other.TryLead(ctx)
	must(t, err)
	if again == nil {
		t.Fatal("lock not released")
	}
	release2()

	// A cancelled context releases the lease too.
	lease, cancel := context.WithCancel(ctx)
	held, _, err = s.TryLead(lease)
	must(t, err)
	if held == nil {
		t.Fatal("lead on lease")
	}
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		again, rel, err := other.TryLead(ctx)
		must(t, err)
		if again != nil {
			rel()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lock not released by context cancel")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestTryLeadLosesTheLock ends the lock connection on the server. The ping notices, the lease
// context ends, and another instance can take the lock.
func TestTryLeadLosesTheLock(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	lease, release, err := s.TryLead(ctx)
	must(t, err)
	if lease == nil {
		t.Fatal("lead not held")
	}
	var killed int
	must(t, s.primary.QueryRow(ctx, `SELECT count(pg_terminate_backend(pid)) FROM pg_locks WHERE locktype = 'advisory' AND granted`).Scan(&killed))
	if killed != 1 {
		t.Fatalf("terminated %d lock holders, want 1", killed)
	}
	select {
	case <-lease.Done():
	case <-time.After(10 * store.LeaseCheckEvery):
		t.Fatal("the lease outlived its lock connection")
	}
	release()

	other := New(newPool(t, dbName(t, s)), nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		again, rel, err := other.TryLead(ctx)
		must(t, err)
		if again != nil {
			rel()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("another instance cannot lead after the lock was lost")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func dbName(t *testing.T, s *Postgres) string {
	t.Helper()
	var name string
	must(t, s.primary.QueryRow(context.Background(), `SELECT current_database()`).Scan(&name))
	return name
}
