package memstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/jcs"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/memstore"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newStore() (*memstore.Store, *clock) {
	s, c := memstore.New(), &clock{t: t0}
	s.Now = c.Now
	return s, c
}

func hashOf(t *testing.T, ev consent.Event) consent.Hash {
	t.Helper()
	doc, err := jcs.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(doc)
	return consent.Hash("sha256:" + hex.EncodeToString(sum[:]))
}

type spec struct {
	id       string
	typ      consent.EventType
	purpose  consent.ID
	at       time.Time
	toSystem consent.ID
}

// extend chains specs after p and returns the write set that commits them.
func extend(t *testing.T, p *consent.Principal, specs ...spec) *store.WriteSet {
	t.Helper()
	next, evs := *p, make([]consent.Event, 0, len(specs))
	for _, sp := range specs {
		ev := consent.Event{
			ID: sp.id, Type: sp.typ, At: sp.at, Principal: p.ID, N: next.N + 1, Prev: next.Head,
			System: "web", Purpose: sp.purpose, ToSystem: sp.toSystem, Channel: "app",
		}
		h := hashOf(t, ev)
		next.N, next.Head = ev.N, &h
		evs = append(evs, ev)
	}
	return &store.WriteSet{Events: evs, Principal: next}
}

func add(t *testing.T, s *memstore.Store, principal string, specs ...spec) {
	t.Helper()
	err := s.Append(ctx, principal, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		return extend(t, p, specs...), nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seed(t *testing.T, s *memstore.Store, rows ...consent.Consent) {
	t.Helper()
	for _, r := range rows {
		err := s.Append(ctx, r.Principal, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
			return &store.WriteSet{Principal: *p, Upserts: []consent.Consent{r}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppendCreatesPrincipalAndChainsEvents(t *testing.T) {
	s, _ := newStore()
	add(t, s, "u1", spec{id: "e1", typ: consent.Given, purpose: "p", at: t0})
	add(t, s, "u1", spec{id: "e2", typ: consent.Withdrawn, purpose: "p", at: t0.Add(time.Minute)})

	evs, err := s.AllEvents(ctx, "u1")
	if err != nil || len(evs) != 2 {
		t.Fatalf("events = %d, err = %v", len(evs), err)
	}
	h1 := hashOf(t, evs[0])
	if evs[0].Prev != nil || evs[1].Prev == nil || *evs[1].Prev != h1 {
		t.Fatalf("chain links wrong: %v %v", evs[0].Prev, evs[1].Prev)
	}
	p, err := s.Principal(ctx, "u1")
	if err != nil || p == nil || p.N != 2 || p.ID != "u1" || *p.Head != hashOf(t, evs[1]) {
		t.Fatalf("principal = %+v, err = %v", p, err)
	}
	page, _ := s.Events(ctx, "u1", 1, 0)
	if len(page) != 1 || page[0].ID != "e2" {
		t.Fatalf("events after 1 = %+v", page)
	}
	page, _ = s.Events(ctx, "u1", 0, 1)
	if len(page) != 1 || page[0].ID != "e1" {
		t.Fatalf("events limit 1 = %+v", page)
	}
}

func TestAppendRejectsBrokenChain(t *testing.T) {
	bad := map[string]func(ws *store.WriteSet){
		"prev":      func(ws *store.WriteSet) { h := consent.Hash("sha256:x"); ws.Events[0].Prev = &h },
		"event n":   func(ws *store.WriteSet) { ws.Events[0].N = 5 },
		"principal": func(ws *store.WriteSet) { ws.Events[0].Principal = "other" },
		"head n":    func(ws *store.WriteSet) { ws.Principal.N = 7 },
		"head":      func(ws *store.WriteSet) { h := consent.Hash("sha256:y"); ws.Principal.Head = &h },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore()
			err := s.Append(ctx, "u1", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
				ws := extend(t, p, spec{id: "e1", typ: consent.Given, purpose: "p", at: t0})
				mutate(ws)
				return ws, nil
			})
			if !errors.Is(err, memstore.ErrChain) {
				t.Fatalf("err = %v, want ErrChain", err)
			}
			if p, _ := s.Principal(ctx, "u1"); p != nil {
				t.Fatalf("principal written: %+v", p)
			}
			if evs, _ := s.AllEvents(ctx, "u1"); len(evs) != 0 {
				t.Fatalf("events written: %d", len(evs))
			}
		})
	}
}

func TestAppendFailureWritesNothing(t *testing.T) {
	s, _ := newStore()
	boom := errors.New("boom")
	err := s.Append(ctx, "u1", func(*consent.Principal, []consent.Consent) (*store.WriteSet, error) { return nil, boom })
	if err != boom {
		t.Fatalf("err = %v", err)
	}
	if err := s.Append(ctx, "u2", func(*consent.Principal, []consent.Consent) (*store.WriteSet, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"u1", "u2"} {
		if p, _ := s.Principal(ctx, id); p != nil {
			t.Fatalf("principal %s exists: %+v", id, p)
		}
	}
}

func TestAppendSerialisesPerPrincipal(t *testing.T) {
	s, _ := newStore()
	started, release := make(chan struct{}), make(chan struct{})
	seen := make(chan int64, 2)
	run := func(id string, hold bool) error {
		return s.Append(ctx, "u1", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
			seen <- p.N
			if hold {
				close(started)
				<-release
			}
			return extend(t, p, spec{id: id, typ: consent.Given, purpose: "p", at: t0}), nil
		})
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs[0] = run("e1", true) }()
	<-started
	go func() { defer wg.Done(); errs[1] = run("e2", false) }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("errs = %v", errs)
	}
	if a, b := <-seen, <-seen; a != 0 || b != 1 {
		t.Fatalf("fn saw N = %d then %d, want 0 then 1", a, b)
	}
	if p, _ := s.Principal(ctx, "u1"); p.N != 2 {
		t.Fatalf("final N = %d", p.N)
	}
}

func TestAppendDifferentPrincipalsDoNotBlock(t *testing.T) {
	s, _ := newStore()
	inside, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.Append(ctx, "u1", func(*consent.Principal, []consent.Consent) (*store.WriteSet, error) {
			close(inside)
			<-release
			return nil, nil
		})
	}()
	<-inside
	add(t, s, "u2", spec{id: "e1", typ: consent.Given, purpose: "p", at: t0})
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyStateMachine(t *testing.T) {
	s, c := newStore()
	h1, h2 := []byte("one"), []byte("two")

	if st, err := s.Begin(ctx, "sys", "k", h1); st != nil || err != nil {
		t.Fatalf("first Begin = %v, %v", st, err)
	}
	if _, err := s.Begin(ctx, "sys", "k", h1); !errors.Is(err, store.ErrInProgress) {
		t.Fatalf("second Begin err = %v", err)
	}
	c.Advance(store.IdempotencyReclaim)
	if st, err := s.Begin(ctx, "sys", "k", h2); st != nil || err != nil {
		t.Fatalf("reclaim Begin = %v, %v", st, err)
	}
	if err := s.Finish(ctx, "sys", "k", store.Stored{Status: 201, Body: []byte("ok")}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Begin(ctx, "sys", "k", h2)
	if err != nil || st.Status != 201 || string(st.Body) != "ok" {
		t.Fatalf("replay = %+v, %v", st, err)
	}
	if _, err := s.Begin(ctx, "sys", "k", h1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("different hash err = %v", err)
	}
	if err := s.Abandon(ctx, "sys", "k"); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Begin(ctx, "sys", "k", h1); st != nil || err != nil {
		t.Fatalf("Begin after Abandon = %v, %v", st, err)
	}
}

func TestAppendFinishesIdempotencyRow(t *testing.T) {
	s, _ := newStore()
	hash := []byte("req")
	if _, err := s.Begin(ctx, "sys", "k", hash); err != nil {
		t.Fatal(err)
	}
	err := s.Append(ctx, "u1", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := extend(t, p, spec{id: "e1", typ: consent.Given, purpose: "p", at: t0})
		ws.Idempotency = &store.IdempotencyFinish{Scope: "sys", Key: "k", RequestHash: hash, Status: 200, Body: []byte("done")}
		return ws, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.Begin(ctx, "sys", "k", hash)
	if err != nil || st.Status != 200 || string(st.Body) != "done" {
		t.Fatalf("replay = %+v, %v", st, err)
	}
}

func TestPurgeIdempotency(t *testing.T) {
	s, c := newStore()
	for _, k := range []string{"a", "b", "c"} {
		if _, err := s.Begin(ctx, "sys", k, nil); err != nil {
			t.Fatal(err)
		}
	}
	c.Advance(time.Hour)
	n, err := s.PurgeIdempotency(ctx, c.Now(), 2)
	if err != nil || n != 2 {
		t.Fatalf("purged %d, %v", n, err)
	}
	if n, _ = s.PurgeIdempotency(ctx, c.Now(), 0); n != 1 {
		t.Fatalf("second purge = %d", n)
	}
}

func feedFixture(t *testing.T) *memstore.Store {
	t.Helper()
	s, _ := newStore()
	add(t, s, "u1",
		spec{id: "e-c", typ: consent.Withdrawn, purpose: "p", at: t0.Add(3 * time.Minute)},
		spec{id: "e-b", typ: consent.Given, purpose: "q", at: t0.Add(time.Minute)},
	)
	add(t, s, "u2",
		spec{id: "e-a", typ: consent.Given, purpose: "p", at: t0.Add(time.Minute)},
		spec{id: "e-m1", typ: consent.Message, purpose: "p", at: t0.Add(4 * time.Minute), toSystem: "sys1"},
		spec{id: "e-m2", typ: consent.Message, at: t0.Add(5 * time.Minute), toSystem: "sys2"},
	)
	n, err := s.Sequence(ctx, 100, map[consent.ID][]consent.ID{"p": {"sys1", "sys2"}})
	if err != nil || n != 5 {
		t.Fatalf("Sequence = %d, %v", n, err)
	}
	return s
}

func TestSequenceOrdersByAtThenIDAndQueuesAcksForStops(t *testing.T) {
	s := feedFixture(t)
	all := store.FeedFilter{Purposes: []consent.ID{"p", "q"}, ToSystem: "sys1"}
	items, _, head, err := s.Read(ctx, 0, 0, all)
	if err != nil || head != 5 {
		t.Fatalf("head = %d, err = %v", head, err)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.Event.ID)
	}
	if want := []string{"e-a", "e-b", "e-c", "e-m1"}; !slices.Equal(ids, want) {
		t.Fatalf("order = %v, want %v", ids, want)
	}
	if n, _ := s.Sequence(ctx, 100, nil); n != 0 {
		t.Fatalf("second Sequence = %d", n)
	}

	status, _, err := s.Systems(ctx, []consent.ID{"sys1", "sys2", "sys3"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if status[0].Unacked != 1 || status[1].Unacked != 1 || status[2].Unacked != 0 {
		t.Fatalf("unacked = %d %d %d, want 1 1 0", status[0].Unacked, status[1].Unacked, status[2].Unacked)
	}
}

func TestSequenceHonoursLimit(t *testing.T) {
	s, _ := newStore()
	add(t, s, "u1",
		spec{id: "e1", typ: consent.Given, purpose: "p", at: t0},
		spec{id: "e2", typ: consent.Given, purpose: "p", at: t0.Add(time.Second)},
		spec{id: "e3", typ: consent.Given, purpose: "p", at: t0.Add(2 * time.Second)},
	)
	if n, _ := s.Sequence(ctx, 2, nil); n != 2 {
		t.Fatalf("first = %d", n)
	}
	if n, _ := s.Sequence(ctx, 2, nil); n != 1 {
		t.Fatalf("second = %d", n)
	}
	_, _, head, _ := s.Read(ctx, 0, 1, store.FeedFilter{})
	if head != 3 {
		t.Fatalf("head = %d", head)
	}
}

func TestReadFilterAndCursorArithmetic(t *testing.T) {
	s := feedFixture(t)
	f := store.FeedFilter{Purposes: []consent.ID{"p"}, ToSystem: "sys1"}

	full, next, head, _ := s.Read(ctx, 0, 2, f)
	if len(full) != 2 || next != full[1].Seq || head != 5 {
		t.Fatalf("full page: n=%d next=%d head=%d", len(full), next, head)
	}
	if full[0].Event.ID != "e-a" || full[1].Event.ID != "e-c" {
		t.Fatalf("full page ids = %s, %s", full[0].Event.ID, full[1].Event.ID)
	}

	partial, next, head, _ := s.Read(ctx, 0, 10, f)
	if len(partial) != 3 || next != 5 || head != 5 {
		t.Fatalf("partial page: n=%d next=%d head=%d", len(partial), next, head)
	}
	if partial[2].Event.ID != "e-m1" {
		t.Fatalf("message to sys1 missing: %s", partial[2].Event.ID)
	}

	empty, next, head, _ := s.Read(ctx, 100, 10, f)
	if len(empty) != 0 || next != 5 || head != 5 {
		t.Fatalf("beyond head: n=%d next=%d head=%d", len(empty), next, head)
	}

	narrow, next, _, _ := s.Read(ctx, 2-store.FeedWindow, 10, f)
	if len(narrow) != 1 || narrow[0].Seq != 1 || next != 2 {
		t.Fatalf("window cap: n=%d next=%d", len(narrow), next)
	}
}

func TestReadDeliversConfigPublishedToEverySystem(t *testing.T) {
	s, _ := newStore()
	add(t, s, consent.FiduciaryChain, spec{id: "cfg", typ: consent.ConfigPublished, at: t0})
	if _, err := s.Sequence(ctx, 10, nil); err != nil {
		t.Fatal(err)
	}
	items, _, _, _ := s.Read(ctx, 0, 10, store.FeedFilter{ToSystem: "any"})
	if len(items) != 1 || items[0].Event.ID != "cfg" {
		t.Fatalf("items = %+v", items)
	}
}

func TestAckAcknowledgesAndRejects(t *testing.T) {
	s := feedFixture(t)
	rejected, err := s.Ack(ctx, "sys1", []string{"e-c", "nope", "e-a"})
	if err != nil || !slices.Equal(rejected, []string{"nope", "e-a"}) {
		t.Fatalf("rejected = %v, %v", rejected, err)
	}
	if rejected, _ = s.Ack(ctx, "sys1", []string{"e-c"}); len(rejected) != 0 {
		t.Fatalf("repeat ack rejected %v", rejected)
	}
	if rejected, _ = s.Ack(ctx, "sys3", []string{"e-c"}); !slices.Equal(rejected, []string{"e-c"}) {
		t.Fatalf("unmapped system rejected = %v", rejected)
	}
}

func TestSystemsReportsCursorLagAndOverdue(t *testing.T) {
	s := feedFixture(t)
	if err := s.Touch(ctx, "sys1", 3); err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return t0.Add(time.Hour) }
	status, head, err := s.Systems(ctx, []consent.ID{"sys1", "sys2"}, time.Minute)
	if err != nil || head != 5 {
		t.Fatalf("head = %d, %v", head, err)
	}
	a, b := status[0], status[1]
	if a.Cursor == nil || *a.Cursor != 3 || a.Lag != 2 || !a.LastReadAt.Equal(t0) {
		t.Fatalf("sys1 = %+v", a)
	}
	if b.Cursor != nil || b.Lag != 5 || b.Unacked != 1 || b.UnackedOverdue != 1 {
		t.Fatalf("sys2 = %+v", b)
	}
	if want := t0.Add(3 * time.Minute); !b.OldestUnacked.Equal(want) {
		t.Fatalf("oldest unacked = %v, want %v", b.OldestUnacked, want)
	}
}

func listFixture(t *testing.T, s *memstore.Store, now time.Time) {
	t.Helper()
	future, past := now.Add(24*time.Hour), now.Add(-24*time.Hour)
	row := func(id string, base consent.Base, version int, mod func(*consent.Consent)) consent.Consent {
		c := consent.Consent{Principal: id, Purpose: "p", Base: base, PurposeVersion: version}
		if mod != nil {
			mod(&c)
		}
		return c
	}
	seed(t, s,
		row("a-active", consent.BaseGiven, 2, nil),
		row("b-active-dated", consent.BaseGiven, 2, func(c *consent.Consent) { c.ExpiresAt = future }),
		row("c-old-version", consent.BaseGiven, 1, func(c *consent.Consent) { c.NoticePending = true }),
		row("d-grace", consent.BaseGiven, 2, func(c *consent.Consent) { c.GraceEnds = future }),
		row("e-superseded", consent.BaseSuperseded, 1, func(c *consent.Consent) { c.StaleNotice = true }),
		row("f-expired", consent.BaseExpired, 2, nil),
		row("g-lapsed", consent.BaseGiven, 2, func(c *consent.Consent) { c.ExpiresAt = past }),
		row("h-lapsed-grace", consent.BaseGiven, 2, func(c *consent.Consent) { c.ExpiresAt, c.GraceEnds = past, future }),
		row("i-declined", consent.BaseDeclined, 2, nil),
		row("j-withdrawn", consent.BaseWithdrawn, 2, nil),
	)
	seed(t, s, consent.Consent{Principal: "z-other", Purpose: "other", Base: consent.BaseGiven, PurposeVersion: 2})
}

func principalsOf(rows []consent.Consent) []string {
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.Principal)
	}
	return ids
}

func TestListConsentsByState(t *testing.T) {
	s, c := newStore()
	listFixture(t, s, c.Now())
	cases := map[consent.State][]string{
		consent.Active:          {"a-active", "b-active-dated"},
		consent.StateSuperseded: {"d-grace", "e-superseded"},
		consent.StateExpired:    {"f-expired", "g-lapsed", "h-lapsed-grace"},
		consent.StateDeclined:   {"i-declined"},
		consent.StateWithdrawn:  {"j-withdrawn"},
	}
	for state, want := range cases {
		rows, next, asOf, err := s.ListConsents(ctx, store.ListFilter{Purpose: "p", State: state, SupersededBelow: 2}, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := principalsOf(rows); !slices.Equal(got, want) || next != "" || !asOf.Equal(c.Now()) {
			t.Errorf("%s: got %v next %q asOf %v, want %v", state, got, next, asOf, want)
		}
	}
	rows, _, _, _ := s.ListConsents(ctx, store.ListFilter{Purpose: "p"}, "", 0)
	if len(rows) != 10 {
		t.Errorf("empty state lists %d rows, want 10", len(rows))
	}
}

func TestListConsentsFlagsAndPaging(t *testing.T) {
	s, c := newStore()
	listFixture(t, s, c.Now())
	yes := true
	rows, _, _, _ := s.ListConsents(ctx, store.ListFilter{Purpose: "p", NoticePending: &yes}, "", 0)
	if got := principalsOf(rows); !slices.Equal(got, []string{"c-old-version"}) {
		t.Errorf("notice pending = %v", got)
	}
	rows, _, _, _ = s.ListConsents(ctx, store.ListFilter{Purpose: "p", StaleNotice: &yes}, "", 0)
	if got := principalsOf(rows); !slices.Equal(got, []string{"e-superseded"}) {
		t.Errorf("stale notice = %v", got)
	}

	var all []string
	cursor := ""
	for {
		page, next, _, err := s.ListConsents(ctx, store.ListFilter{Purpose: "p"}, cursor, 4)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, principalsOf(page)...)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(all) != 10 || !slices.IsSorted(all) {
		t.Errorf("paged listing = %v", all)
	}
}

func TestDigestDay(t *testing.T) {
	s, _ := newStore()
	ist := time.FixedZone("IST", 5*3600+1800)
	at := time.Date(2026, 6, 14, 9, 0, 0, 0, ist)
	valid := consent.Result{Principal: "u1", Purpose: "p", Valid: true}
	invalid := consent.Result{Principal: "u2", Purpose: "p", Reason: consent.ReasonDeclined}
	if err := s.LogChecks(ctx, "sys", at, []consent.Result{invalid, valid}); err != nil {
		t.Fatal(err)
	}
	if err := s.LogChecks(ctx, "sys", at.AddDate(0, 0, 1), []consent.Result{valid}); err != nil {
		t.Fatal(err)
	}

	lines := `{"at":"2026-06-14T03:30:00.000000Z","principal":"u1","purpose":"p","reason":null,"system":"sys","valid":true}` + "\n" +
		`{"at":"2026-06-14T03:30:00.000000Z","principal":"u2","purpose":"p","reason":"declined","system":"sys","valid":false}` + "\n"
	sum := sha256.Sum256([]byte(lines))
	want := store.Digest{Day: "2026-06-14", Partition: "checks_2026_06", Count: 2, Hash: consent.Hash("sha256:" + hex.EncodeToString(sum[:]))}

	got, err := s.DigestDay(ctx, time.Date(2026, 6, 14, 22, 0, 0, 0, time.UTC))
	if err != nil || got != want {
		t.Fatalf("digest = %+v, %v\nwant %+v", got, err, want)
	}
	again, _ := s.DigestDay(ctx, time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC))
	if again != got {
		t.Fatalf("digest not deterministic: %+v vs %+v", again, got)
	}

	if err := s.LogChecks(ctx, "sys", at, []consent.Result{{Principal: "u3", Purpose: "p", Reason: consent.ReasonExpired}}); err != nil {
		t.Fatal(err)
	}
	changed, _ := s.DigestDay(ctx, at)
	if changed.Hash == got.Hash || changed.Count != 3 {
		t.Fatalf("digest did not change: %+v", changed)
	}
}

func TestChecksOfPagesNewestFirst(t *testing.T) {
	s, _ := newStore()
	for i := range 5 {
		at := t0.Add(time.Duration(i) * time.Hour)
		if err := s.LogChecks(ctx, "sys", at, []consent.Result{{Principal: "u1", Purpose: "p", Valid: true}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.LogChecks(ctx, "sys", t0, []consent.Result{{Principal: "u2", Purpose: "p"}}); err != nil {
		t.Fatal(err)
	}
	page, next, err := s.ChecksOf(ctx, "u1", time.Time{}, time.Time{}, "", 2)
	if err != nil || len(page) != 2 || next != "2" || !page[0].At.Equal(t0.Add(4*time.Hour)) {
		t.Fatalf("page 1 = %+v next %q err %v", page, next, err)
	}
	page, next, _ = s.ChecksOf(ctx, "u1", time.Time{}, time.Time{}, next, 10)
	if len(page) != 3 || next != "" {
		t.Fatalf("page 2 = %d next %q", len(page), next)
	}
	page, _, _ = s.ChecksOf(ctx, "u1", t0.Add(time.Hour), t0.Add(2*time.Hour), "", 0)
	if len(page) != 2 {
		t.Fatalf("range = %d", len(page))
	}
	if _, _, err := s.ChecksOf(ctx, "u1", time.Time{}, time.Time{}, "x", 1); err == nil {
		t.Fatal("bad cursor accepted")
	}
}

func TestHasDigest(t *testing.T) {
	s, _ := newStore()
	err := s.Append(ctx, consent.FiduciaryChain, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := extend(t, p, spec{id: "d1", typ: consent.ChecksDigest, at: t0})
		ws.Events[0].Day = "2026-06-13"
		h := hashOf(t, ws.Events[0])
		ws.Principal.Head = &h
		return ws, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for day, want := range map[string]bool{"2026-06-13": true, "2026-06-14": false} {
		d, _ := time.Parse("2006-01-02", day)
		if got, _ := s.HasDigest(ctx, d.Add(5*time.Hour)); got != want {
			t.Errorf("HasDigest(%s) = %v", day, got)
		}
	}
}

func publishedVersion(n int) config.Version {
	return config.Version{Number: n, Hash: "sha256:v", PublishedBy: "ops", PublishedAt: t0}
}

func receives(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(time.Second):
		return false
	}
}

func TestPublishChainsEventAndSignalsWatch(t *testing.T) {
	s, _ := newStore()
	wctx, cancel := context.WithCancel(ctx)
	ch, err := s.Watch(wctx)
	if err != nil {
		t.Fatal(err)
	}
	ev := consent.Event{ID: "cfg1", Type: consent.ConfigPublished, At: t0, Version: 1}
	v, err := s.Publish(ctx, 0, publishedVersion(99), ev)
	if err != nil || v.Number != 1 {
		t.Fatalf("Publish = %+v, %v", v, err)
	}
	if !receives(ch) {
		t.Fatal("Watch did not fire on Publish")
	}
	evs, _ := s.AllEvents(ctx, consent.FiduciaryChain)
	p, _ := s.Principal(ctx, consent.FiduciaryChain)
	if len(evs) != 1 || evs[0].N != 1 || p.N != 1 || *p.Head != hashOf(t, evs[0]) {
		t.Fatalf("chain after publish: events %+v principal %+v", evs, p)
	}
	if got, err := s.Version(ctx, 1); err != nil || got.PublishedBy != "ops" {
		t.Fatalf("Version(1) = %+v, %v", got, err)
	}
	if _, err := s.Version(ctx, 2); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Version(2) err = %v", err)
	}

	cancel()
	for range ch {
	}
}

func TestPublishConflict(t *testing.T) {
	s, _ := newStore()
	ev := func(id string) consent.Event { return consent.Event{ID: id, Type: consent.ConfigPublished, At: t0} }
	if _, err := s.Publish(ctx, 0, publishedVersion(1), ev("c1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, 0, publishedVersion(1), ev("c2")); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale previous err = %v", err)
	}
	if _, err := s.Publish(ctx, 1, publishedVersion(2), ev("c3")); err != nil {
		t.Fatal(err)
	}
	vs, _ := s.Versions(ctx)
	evs, _ := s.AllEvents(ctx, consent.FiduciaryChain)
	if len(vs) != 2 || vs[0].Number != 1 || vs[1].Number != 2 || len(evs) != 2 {
		t.Fatalf("versions %d events %d", len(vs), len(evs))
	}
}

func TestWriteSetConfigSignalsWatchAndConflicts(t *testing.T) {
	s, _ := newStore()
	ch, _ := s.Watch(ctx)
	publish := func(n int) error {
		return s.Append(ctx, consent.FiduciaryChain, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
			ws := extend(t, p, spec{id: "cfg", typ: consent.ConfigPublished, at: t0})
			v := publishedVersion(n)
			ws.Config = &v
			return ws, nil
		})
	}
	if err := publish(1); err != nil {
		t.Fatal(err)
	}
	if !receives(ch) {
		t.Fatal("Watch did not fire on WriteSet.Config")
	}
	err := s.Append(ctx, consent.FiduciaryChain, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := extend(t, p, spec{id: "cfg-dup", typ: consent.ConfigPublished, at: t0})
		v := publishedVersion(1)
		ws.Config = &v
		return ws, nil
	})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate version err = %v", err)
	}
	if evs, _ := s.AllEvents(ctx, consent.FiduciaryChain); len(evs) != 1 {
		t.Fatalf("conflicting write left %d events", len(evs))
	}
}

func TestReturnedValuesAreCopies(t *testing.T) {
	s, _ := newStore()
	yes := true
	err := s.Append(ctx, "u1", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := extend(t, p, spec{id: "e1", typ: consent.Given, purpose: "p", at: t0})
		ws.Events[0].Custom = consent.Custom{"k": "v", "nested": map[string]any{"a": "b"}}
		ws.Events[0].Notice = &consent.NoticeRef{ID: "n", Hash: "sha256:n"}
		ws.Events[0].ChildOrWard = &yes
		h := hashOf(t, ws.Events[0])
		ws.Principal.Head = &h
		ws.Upserts = []consent.Consent{{Principal: "u1", Purpose: "p", Notice: ws.Events[0].Notice}}
		return ws, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	evs, _ := s.AllEvents(ctx, "u1")
	evs[0].Custom["k"] = "changed"
	evs[0].Custom["nested"].(map[string]any)["a"] = "changed"
	evs[0].Notice.Hash = "changed"
	*evs[0].ChildOrWard = false
	again, _ := s.AllEvents(ctx, "u1")
	if again[0].Custom["k"] != "v" || again[0].Custom["nested"].(map[string]any)["a"] != "b" ||
		again[0].Notice.Hash != "sha256:n" || !*again[0].ChildOrWard {
		t.Fatalf("event mutated through a returned copy: %+v", again[0])
	}

	p, _ := s.Principal(ctx, "u1")
	*p.Head = "changed"
	if p2, _ := s.Principal(ctx, "u1"); *p2.Head == "changed" {
		t.Fatal("principal head mutated through a returned copy")
	}
	rows, _ := s.ConsentsOf(ctx, "u1")
	rows[0].Notice.Hash = "changed"
	if rows2, _ := s.ConsentsOf(ctx, "u1"); rows2[0].Notice.Hash != "sha256:n" {
		t.Fatal("consent row mutated through a returned copy")
	}
	if evs[0].Notice == again[0].Notice {
		t.Fatal("copies share a pointer")
	}
}

func TestSnapshot(t *testing.T) {
	s, _ := newStore()
	add(t, s, "u1", spec{id: "e1", typ: consent.Given, purpose: "p", at: t0})
	seed(t, s,
		consent.Consent{Principal: "u1", Purpose: "p", Base: consent.BaseGiven},
		consent.Consent{Principal: "u1", Purpose: "q", Base: consent.BaseGiven},
	)
	ps, rows, err := s.Snapshot(ctx, []string{"u1", "ghost"}, []consent.ID{"p", "r"})
	if err != nil || len(ps) != 1 || ps["u1"] == nil || len(rows) != 1 || rows[0].Purpose != "p" {
		t.Fatalf("snapshot = %+v %+v %v", ps, rows, err)
	}
}

func TestKeys(t *testing.T) {
	s, c := newStore()
	k := store.APIKey{ID: "k1", System: "web", SecretHash: []byte("h")}
	if err := s.CreateAPIKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if _, err := s.APIKey(ctx, "k1", []byte("wrong")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("wrong secret err = %v", err)
	}
	if got, err := s.APIKey(ctx, "k1", []byte("h")); err != nil || got.System != "web" {
		t.Fatalf("APIKey = %+v, %v", got, err)
	}
	if err := s.RevokeAPIKey(ctx, "k1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.APIKey(ctx, "k1", []byte("h")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoked err = %v", err)
	}
	if err := s.RevokeAPIKey(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoke missing err = %v", err)
	}

	if err := s.AddSigningKey(ctx, store.SigningKey{KID: "s1", PublicKey: []byte("pk"), CreatedAt: c.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireSigningKey(ctx, "s1", c.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireSigningKey(ctx, "s2", c.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retire missing err = %v", err)
	}
	keys, _ := s.SigningKeys(ctx)
	if len(keys) != 1 || !keys[0].RetiredAt.Equal(c.Now()) {
		t.Fatalf("signing keys = %+v", keys)
	}
}

func TestTryLead(t *testing.T) {
	s, _ := newStore()
	lease, release, _ := s.TryLead(ctx)
	if lease == nil {
		t.Fatal("first caller not leader")
	}
	if lease2, _, _ := s.TryLead(ctx); lease2 != nil {
		t.Fatal("second caller became leader")
	}
	release()
	if lease.Err() == nil {
		t.Fatal("lease outlived release")
	}
	if lease3, _, _ := s.TryLead(ctx); lease3 == nil {
		t.Fatal("leadership not released")
	}
}

func TestJobCandidates(t *testing.T) {
	s, c := newStore()
	now := c.Now()
	h := time.Hour
	given := func(id string, mod func(*consent.Consent)) consent.Consent {
		r := consent.Consent{Principal: id, Purpose: "p", Base: consent.BaseGiven, PurposeVersion: 1}
		mod(&r)
		return r
	}
	seed(t, s,
		given("expired", func(r *consent.Consent) { r.ExpiresAt = now.Add(-h) }),
		given("expiring", func(r *consent.Consent) { r.ExpiresAt = now.Add(h) }),
		given("graced", func(r *consent.Consent) { r.GraceEnds = now.Add(-h) }),
		given("reminded", func(r *consent.Consent) { r.GraceEnds, r.RemindedAt = now.Add(h), now }),
		given("plain", func(*consent.Consent) {}),
		consent.Consent{Principal: "withdrawn", Purpose: "p", Base: consent.BaseWithdrawn, ExpiresAt: now.Add(-h)},
	)
	exp, _ := s.ExpiredCandidates(ctx, now, 0)
	if got := principalsOf(exp); !slices.Equal(got, []string{"expired"}) {
		t.Errorf("expired = %v", got)
	}
	grace, _ := s.GraceEndedCandidates(ctx, now, 0)
	if got := principalsOf(grace); !slices.Equal(got, []string{"graced"}) {
		t.Errorf("grace ended = %v", got)
	}
	rem, _ := s.ReminderCandidates(ctx, now.Add(2*h), 0)
	if got := principalsOf(rem); !slices.Equal(got, []string{"expired", "expiring", "graced"}) {
		t.Errorf("reminders = %v", got)
	}
	if rem, _ = s.ReminderCandidates(ctx, now.Add(2*h), 2); len(rem) != 2 {
		t.Errorf("limited reminders = %d", len(rem))
	}
}

func TestStampGrace(t *testing.T) {
	s, c := newStore()
	ends := c.Now().Add(24 * time.Hour)
	seed(t, s,
		consent.Consent{Principal: "old", Purpose: "p", Base: consent.BaseGiven, PurposeVersion: 1},
		consent.Consent{Principal: "new", Purpose: "p", Base: consent.BaseGiven, PurposeVersion: 2},
		consent.Consent{Principal: "stamped", Purpose: "p", Base: consent.BaseGiven, PurposeVersion: 1, GraceEnds: c.Now()},
		consent.Consent{Principal: "other", Purpose: "q", Base: consent.BaseGiven, PurposeVersion: 1},
	)
	n, err := s.StampGrace(ctx, "p", 2, ends, 10)
	if err != nil || n != 1 {
		t.Fatalf("stamped %d, %v", n, err)
	}
	rows, _ := s.ConsentsOf(ctx, "old")
	if !rows[0].GraceEnds.Equal(ends) {
		t.Fatalf("grace_ends = %v", rows[0].GraceEnds)
	}
	if n, _ = s.StampGrace(ctx, "p", 2, ends, 10); n != 0 {
		t.Fatalf("second stamp = %d", n)
	}
}

func TestComputeStats(t *testing.T) {
	s, c := newStore()
	now := c.Now()
	day := 24 * time.Hour
	if _, err := s.LatestStats(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("empty LatestStats err = %v", err)
	}
	seed(t, s,
		consent.Consent{Principal: "a", Purpose: "p", Base: consent.BaseGiven, ExpiresAt: now.Add(3 * day), StaleNotice: true},
		consent.Consent{Principal: "b", Purpose: "p", Base: consent.BaseGiven, ExpiresAt: now.Add(90 * day), NoticePending: true},
		consent.Consent{Principal: "c", Purpose: "p", Base: consent.BaseSuperseded},
		consent.Consent{Principal: "d", Purpose: "p", Base: consent.BaseDeclined},
	)
	add(t, s, "a",
		spec{id: "e1", typ: consent.Given, purpose: "p", at: now.Add(-day)},
		spec{id: "e2", typ: consent.Given, purpose: "p", at: now.Add(-40 * day)},
		spec{id: "e3", typ: consent.NoticeSent, purpose: "p", at: now},
	)
	if _, err := s.Sequence(ctx, 10, map[consent.ID][]consent.ID{"p": {"sys"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ack(ctx, "sys", nil); err != nil {
		t.Fatal(err)
	}
	days := 7
	purposes := []consent.Purpose{{ID: "p", ExpiryReminderDays: &days}}
	got, err := s.ComputeStats(ctx, now, purposes, []consent.ID{"sys"}, consent.Policy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ps := got.Purposes["p"]
	if ps.ByState[consent.Active] != 2 || ps.ByState[consent.StateSuperseded] != 1 || ps.ByState[consent.StateDeclined] != 1 {
		t.Errorf("by state = %v", ps.ByState)
	}
	if ps.StaleNotice != 1 || ps.NoticePending != 1 || ps.ExpiringWithinReminder != 1 || ps.NeedsReconsent != 1 {
		t.Errorf("counts = %+v", ps)
	}
	if got.Channels30d["app"][consent.Given] != 1 || got.Channels30d["app"][consent.NoticeSent] != 0 {
		t.Errorf("channels = %v", got.Channels30d)
	}
	latest, err := s.LatestStats(ctx)
	if err != nil || !latest.AsOf.Equal(now) || got.Unacknowledged["sys"] != 0 {
		t.Errorf("latest = %+v, %v", latest, err)
	}
}
