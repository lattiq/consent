package postgres

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

func TestSnapshot(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Now().Truncate(time.Microsecond)
	appendEvent(t, s, "p1", eventOf(consent.Given, "marketing"), given("p1", "marketing", "", now, time.Hour))
	appendEvent(t, s, "p1", eventOf(consent.Given, "analytics"), given("p1", "analytics", "", now, 0))
	appendEvent(t, s, "p2", eventOf(consent.Given, "other"), given("p2", "other", "", now, 0))

	for _, unknown := range []int{1, 64} {
		ids := []string{"p1", "p2"}
		for i := range unknown {
			ids = append(ids, fmt.Sprintf("nobody%d", i))
		}
		ps, rows, err := s.Snapshot(ctx, ids, []consent.ID{"marketing", "other"})
		must(t, err)
		if len(ps) != 2 || ps["p1"].N != 2 || ps["p2"].N != 1 || ps["nobody0"] != nil {
			t.Fatalf("%d ids, principals: %+v", len(ids), ps)
		}
		if len(rows) != 2 {
			t.Fatalf("%d ids, rows: %+v", len(ids), rows)
		}
		keys := []string{rows[0].Principal + "/" + string(rows[0].Purpose), rows[1].Principal + "/" + string(rows[1].Purpose)}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"p1/marketing", "p2/other"}) {
			t.Fatalf("%d ids, rows: %v", len(ids), keys)
		}
	}
	ps, rows, err := s.Snapshot(ctx, []string{"nobody"}, []consent.ID{"marketing"})
	must(t, err)
	if len(ps) != 0 || len(rows) != 0 {
		t.Fatalf("unknown principal: %v %v", ps, rows)
	}
}

func TestListConsents(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Now().Truncate(time.Microsecond)
	seedRows(t, s, now)
	appendEvent(t, s, "p7", eventOf(consent.Given, "marketing"), func() consent.Consent {
		c := given("p7", "marketing", "", now, 0)
		c.Base = consent.BaseSuperseded
		return c
	}())
	appendEvent(t, s, "p8", eventOf(consent.Given, "marketing"), func() consent.Consent {
		c := given("p8", "marketing", "", now, 0)
		c.PurposeVersion = 3
		return c
	}())
	appendEvent(t, s, "p9", eventOf(consent.Given, "analytics"), given("p9", "analytics", "", now, 0))

	list := func(f store.ListFilter) []string {
		t.Helper()
		var out []string
		cursor := ""
		for {
			items, next, asOf, err := s.ListConsents(ctx, f, cursor, 2)
			must(t, err)
			if asOf.IsZero() {
				t.Fatal("as_of missing")
			}
			out = append(out, principals(items)...)
			if next == "" {
				return out
			}
			cursor = next
		}
	}
	tru, fals := true, false
	cases := []struct {
		name string
		f    store.ListFilter
		want []string
	}{
		{"all", store.ListFilter{Purpose: "marketing"}, []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8"}},
		{"active, nothing superseded", store.ListFilter{Purpose: "marketing", State: consent.Active}, []string{"p2", "p3", "p6", "p8"}},
		{"active below 3", store.ListFilter{Purpose: "marketing", State: consent.Active, SupersededBelow: 3}, []string{"p8"}},
		{"superseded", store.ListFilter{Purpose: "marketing", State: consent.StateSuperseded}, []string{"p4", "p7"}},
		{"expired", store.ListFilter{Purpose: "marketing", State: consent.StateExpired}, []string{"p1"}},
		{"declined", store.ListFilter{Purpose: "marketing", State: consent.StateDeclined}, []string{"p5"}},
		{"withdrawn", store.ListFilter{Purpose: "marketing", State: consent.StateWithdrawn}, nil},
		{"notice pending", store.ListFilter{Purpose: "marketing", NoticePending: &tru}, []string{"p6"}},
		{"not stale", store.ListFilter{Purpose: "marketing", State: consent.Active, StaleNotice: &fals}, []string{"p2", "p3", "p8"}},
		{"other purpose", store.ListFilter{Purpose: "analytics"}, []string{"p9"}},
	}
	for _, c := range cases {
		if got := list(c.f); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if _, _, _, err := s.ListConsents(ctx, store.ListFilter{Purpose: "marketing", State: consent.NeverAsked}, "", 10); err == nil {
		t.Fatal("never_asked listed")
	}
}

func TestListConsentsExpiredWinsOverGrace(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := time.Now().Truncate(time.Microsecond)
	appendEvent(t, s, "g1", eventOf(consent.Given, "graced"), func() consent.Consent {
		c := given("g1", "graced", "", now.Add(-48*time.Hour), 24*time.Hour)
		c.GraceEnds = now.Add(24 * time.Hour)
		return c
	}())
	appendEvent(t, s, "g2", eventOf(consent.Given, "graced"), func() consent.Consent {
		c := given("g2", "graced", "", now.Add(-time.Hour), 0)
		c.GraceEnds = now.Add(24 * time.Hour)
		return c
	}())
	for state, want := range map[consent.State][]string{consent.StateExpired: {"g1"}, consent.StateSuperseded: {"g2"}} {
		items, _, _, err := s.ListConsents(ctx, store.ListFilter{Purpose: "graced", State: state}, "", 10)
		must(t, err)
		if got := principals(items); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", state, got, want)
		}
	}
}
