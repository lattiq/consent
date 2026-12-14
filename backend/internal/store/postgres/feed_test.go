package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

type feedRow struct {
	seq     int64
	eventID string
	at      time.Time
}

func feedRows(t *testing.T, s *Postgres) []feedRow {
	t.Helper()
	rows, _ := s.primary.Query(context.Background(), `SELECT seq, event_id::text, at FROM feed ORDER BY seq`)
	var out []feedRow
	for rows.Next() {
		var r feedRow
		must(t, rows.Scan(&r.seq, &r.eventID, &r.at))
		out = append(out, r)
	}
	return out
}

// TestSequencerNoGapsNoReorders drains while 20 writers append: every event is numbered exactly
// once, seq is dense from 1, and within each drain the order is (at, event_id). [ADR-0002]
func TestSequencerNoGapsNoReorders(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	const writers, each = 20, 10
	var wg sync.WaitGroup
	stop, done := make(chan struct{}), make(chan struct{})
	var batches [][2]int64 // seq ranges per drain
	var seqErr error
	go func() {
		defer close(done)
		var assigned int64
		for stopped := false; ; {
			n, err := s.Sequence(ctx, 7, nil)
			if err != nil {
				seqErr = err
				return
			}
			if n > 0 {
				batches = append(batches, [2]int64{assigned + 1, assigned + int64(n)})
				assigned += int64(n)
			}
			if stopped && n == 0 {
				return
			}
			select {
			case <-stop:
				stopped = true
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				appendEvent(t, s, fmt.Sprintf("w%d", w), eventOf(consent.Given, "marketing"))
			}
		}()
	}
	wg.Wait()
	close(stop)
	<-done
	must(t, seqErr)
	var queued int
	must(t, s.primary.QueryRow(ctx, `SELECT count(*) FROM unsequenced`).Scan(&queued))
	if queued != 0 {
		t.Fatalf("%d rows left in the queue", queued)
	}

	rows := feedRows(t, s)
	if len(rows) != writers*each {
		t.Fatalf("%d feed rows, want %d", len(rows), writers*each)
	}
	for i, r := range rows {
		if r.seq != int64(i+1) {
			t.Fatalf("gap: row %d has seq %d", i, r.seq)
		}
	}
	var events int
	must(t, s.primary.QueryRow(ctx, `SELECT count(DISTINCT event_id) FROM feed`).Scan(&events))
	if events != len(rows) {
		t.Fatalf("%d distinct events in %d rows", events, len(rows))
	}
	for _, b := range batches {
		batch := rows[b[0]-1 : b[1]]
		if !slices.IsSortedFunc(batch, func(a, c feedRow) int {
			if n := a.at.Compare(c.at); n != 0 {
				return n
			}
			return cmpString(a.eventID, c.eventID)
		}) {
			t.Fatalf("drain %v is not in (at, event_id) order", b)
		}
	}
	if len(batches) < 3 {
		t.Fatalf("only %d drains; the test did not exercise incremental numbering", len(batches))
	}
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// seed writes a small feed: a given and a withdrawn on marketing, a declined on analytics, a
// message to crm, and a config_published on the fiduciary chain, then sequences with crm and
// sms mapped to marketing.
func seedFeed(t *testing.T, s *Postgres) (events []consent.Event) {
	t.Helper()
	ctx := context.Background()
	events = append(events, appendEvent(t, s, "p1", eventOf(consent.Given, "marketing")))
	events = append(events, appendEvent(t, s, "p1", eventOf(consent.Withdrawn, "marketing")))
	events = append(events, appendEvent(t, s, "p2", eventOf(consent.Declined, "analytics")))
	events = append(events, appendEvent(t, s, "p2", consent.Event{Type: consent.Message, Purpose: "marketing", ToSystem: "crm", Template: "consent_given", Language: "en", Text: "hi"}))
	events = append(events, appendEvent(t, s, consent.FiduciaryChain, consent.Event{Type: consent.ConfigPublished, Version: 1, Hash: "sha256:x", By: "admin"}))
	n, err := s.Sequence(ctx, 1000, map[consent.ID][]consent.ID{"marketing": {"crm", "sms"}})
	must(t, err)
	if n != 5 {
		t.Fatalf("sequenced %d", n)
	}
	return events
}

func TestFeedReadFilterAndCursor(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	events := seedFeed(t, s)
	types := func(items []consent.Sequenced) []consent.EventType {
		var out []consent.EventType
		for _, it := range items {
			out = append(out, it.Event.Type)
		}
		return out
	}
	items, next, head, err := s.Read(ctx, 0, 100, store.FeedFilter{Purposes: []consent.ID{"marketing"}, ToSystem: "crm"})
	must(t, err)
	if head != 5 || next != 5 || !slices.Equal(types(items), []consent.EventType{consent.Given, consent.Withdrawn, consent.Message, consent.ConfigPublished}) {
		t.Fatalf("crm: %v next %d head %d", types(items), next, head)
	}
	if items[0].Seq != 1 || items[0].Event.ID != events[0].ID || items[0].Event.Actor == nil {
		t.Fatalf("document not round-tripped: %+v", items[0])
	}
	items, next, _, err = s.Read(ctx, 0, 100, store.FeedFilter{Purposes: []consent.ID{"analytics"}, ToSystem: "sms"})
	must(t, err)
	if !slices.Equal(types(items), []consent.EventType{consent.Declined, consent.ConfigPublished}) || next != 5 {
		t.Fatalf("sms: %v next %d", types(items), next)
	}
	items, next, _, err = s.Read(ctx, 0, 100, store.FeedFilter{Purposes: nil, ToSystem: "nobody"})
	must(t, err)
	if !slices.Equal(types(items), []consent.EventType{consent.ConfigPublished}) || next != 5 {
		t.Fatalf("unmapped: %v next %d", types(items), next)
	}
	// Full page: next is the last item's seq; the next page continues from there.
	items, next, _, err = s.Read(ctx, 0, 2, store.FeedFilter{Purposes: []consent.ID{"marketing"}, ToSystem: "crm"})
	must(t, err)
	if len(items) != 2 || next != 2 {
		t.Fatalf("page 1: %d items next %d", len(items), next)
	}
	items, next, _, err = s.Read(ctx, next, 2, store.FeedFilter{Purposes: []consent.ID{"marketing"}, ToSystem: "crm"})
	must(t, err)
	if len(items) != 2 || items[0].Seq != 4 || next != 5 {
		t.Fatalf("page 2: %+v next %d", items, next)
	}
	// Past the head: nothing, next stays at head. Window: next advances by FeedWindow at most.
	items, next, _, err = s.Read(ctx, 5, 2, store.FeedFilter{})
	must(t, err)
	if len(items) != 0 || next != 5 {
		t.Fatalf("at head: %d items next %d", len(items), next)
	}
	_, err = s.primary.Exec(ctx, `INSERT INTO feed (seq, event_id, type, at) VALUES ($1, $2, 'config_published', now())`, store.FeedWindow+50, newUUID())
	must(t, err)
	items, next, head, err = s.Read(ctx, 0, 100, store.FeedFilter{})
	must(t, err)
	if len(items) != 1 || next != store.FeedWindow || head != store.FeedWindow+50 {
		t.Fatalf("window: %d items next %d head %d", len(items), next, head)
	}
}

func TestAckAndSystems(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	events := seedFeed(t, s)
	withdrawn, given := events[1].ID, events[0].ID
	var pending int
	must(t, s.primary.QueryRow(ctx, `SELECT count(*) FROM pending_acks`).Scan(&pending))
	if pending != 2 {
		t.Fatalf("pending acks: %d, want one per mapped system", pending)
	}
	_, err := s.primary.Exec(ctx, `UPDATE pending_acks SET at = now() - interval '2 hours' WHERE system_id = 'sms'`)
	must(t, err)

	must(t, s.Touch(ctx, "crm", 3))
	systems, head, err := s.Systems(ctx, []consent.ID{"crm", "sms", "never"}, time.Hour)
	must(t, err)
	if head != 5 || len(systems) != 3 {
		t.Fatalf("head %d systems %d", head, len(systems))
	}
	crm, sms, never := systems[0], systems[1], systems[2]
	if crm.Cursor == nil || *crm.Cursor != 3 || crm.Lag != 2 || crm.Unacked != 1 || crm.UnackedOverdue != 0 || crm.OldestUnacked.IsZero() || crm.LastReadAt.IsZero() {
		t.Fatalf("crm: %+v", crm)
	}
	if sms.Cursor != nil || sms.Lag != 5 || sms.Unacked != 1 || sms.UnackedOverdue != 1 {
		t.Fatalf("sms: %+v", sms)
	}
	if never.Cursor != nil || never.Lag != 5 || never.Unacked != 0 || !never.OldestUnacked.IsZero() {
		t.Fatalf("never: %+v", never)
	}

	unknown := newUUID()
	rejected, err := s.Ack(ctx, "crm", []string{withdrawn, given, unknown, "not-a-uuid"})
	must(t, err)
	if want := []string{given, unknown, "not-a-uuid"}; !slices.Equal(slices.Sorted(slices.Values(rejected)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("rejected %v, want %v", rejected, want)
	}
	rejected, err = s.Ack(ctx, "crm", []string{withdrawn})
	must(t, err)
	if len(rejected) != 0 {
		t.Fatalf("second ack rejected %v", rejected)
	}
	rejected, err = s.Ack(ctx, "sms", []string{withdrawn})
	must(t, err)
	if len(rejected) != 0 {
		t.Fatalf("sms ack rejected %v", rejected)
	}
	systems, _, err = s.Systems(ctx, []consent.ID{"crm", "sms"}, time.Hour)
	must(t, err)
	if systems[0].Unacked != 0 || systems[1].Unacked != 0 {
		t.Fatalf("after acks: %+v", systems)
	}
	var acks int
	must(t, s.primary.QueryRow(ctx, `SELECT count(*) FROM acks`).Scan(&acks))
	if acks != 2 {
		t.Fatalf("acks rows: %d", acks)
	}
}

// TestSequencerRateHoldsWithBacklog queues 50,000 events and drains them in batches of 1,000.
// Without an index on unsequenced (at, event_id) each batch sorts the whole queue, so the first
// batches cost many times the last. The test compares the median time of the first ten batches,
// when the backlog is largest, with the last ten, and checks that the batch query reads the queue
// through the index. [ADR-0002]
func TestSequencerRateHoldsWithBacklog(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	const total, batch = 50_000, 1000
	_, err := s.primary.Exec(ctx, `WITH e AS (
		  INSERT INTO events (id, principal_id, n, type, at, purpose_id, doc, hash)
		  SELECT gen_random_uuid(), 'p' || g, 1, 'given', now() + g * interval '1 millisecond', 'marketing', '{}', '\x00'
		  FROM generate_series(1, $1) g
		  RETURNING id, at
		)
		INSERT INTO unsequenced (event_id, at) SELECT id, at FROM e`, total)
	must(t, err)
	_, err = s.primary.Exec(ctx, `ANALYZE unsequenced, events`)
	must(t, err)

	var plan string
	rows, _ := s.primary.Query(ctx, `EXPLAIN SELECT u.event_id FROM unsequenced u ORDER BY u.at, u.event_id LIMIT 1000`)
	for rows.Next() {
		var line string
		must(t, rows.Scan(&line))
		plan += line + "\n"
	}
	must(t, rows.Err())
	if !strings.Contains(plan, "unsequenced_order") {
		t.Fatalf("the queue is not read through unsequenced_order:\n%s", plan)
	}

	var took []time.Duration
	for {
		start := time.Now()
		n, err := s.Sequence(ctx, batch, nil)
		must(t, err)
		if n == 0 {
			break
		}
		took = append(took, time.Since(start))
	}
	if len(took) != total/batch {
		t.Fatalf("%d batches, want %d", len(took), total/batch)
	}
	median := func(d []time.Duration) time.Duration {
		d = slices.Clone(d)
		slices.Sort(d)
		return d[len(d)/2]
	}
	first, last := median(took[:10]), median(took[len(took)-10:])
	if first > 3*last {
		t.Fatalf("batch time fell from %v with the full backlog to %v at the end: the drain rate depends on the backlog", first, last)
	}
	t.Logf("median batch time: %v with the backlog full, %v at the end", first, last)
}
