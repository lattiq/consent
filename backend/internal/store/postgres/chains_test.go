package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

func eventOf(typ consent.EventType, purpose consent.ID) consent.Event {
	return consent.Event{Type: typ, Purpose: purpose, PurposeVersion: 1, Choice: consent.Accept, Channel: "web", Method: consent.MethodScreen,
		Actor: &consent.Actor{Type: consent.ActorPrincipal}}
}

// TestAppendSerialisesOnePrincipal: 50 goroutines append to one principal; the chain reads
// n = 1..50 with every prev equal to the previous hash and head equal to the last. [design section 11]
func TestAppendSerialisesOnePrincipal(t *testing.T) {
	s := newStore(t)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			appendEvent(t, s, "p1", eventOf(consent.Given, "marketing"))
		}()
	}
	wg.Wait()
	verifyChain(t, s, "p1", 50)
}

func verifyChain(t *testing.T, s *Postgres, principal string, want int) {
	t.Helper()
	ctx := context.Background()
	events, err := s.AllEvents(ctx, principal)
	must(t, err)
	if len(events) != want {
		t.Fatalf("%d events, want %d", len(events), want)
	}
	var prev *consent.Hash
	for i, ev := range events {
		if ev.N != int64(i+1) {
			t.Fatalf("event %d has n %d", i, ev.N)
		}
		if !consent.SameHash(ev.Prev, prev) {
			t.Fatalf("event n=%d prev does not link", ev.N)
		}
		h := hashEvent(t, ev)
		prev = &h
	}
	p, err := s.Principal(ctx, principal)
	must(t, err)
	if p == nil || p.N != int64(want) || !consent.SameHash(p.Head, prev) {
		t.Fatalf("principal row %+v does not match chain head %v", p, prev)
	}
	var hashes [][]byte
	rows, _ := s.primary.Query(ctx, `SELECT hash FROM events WHERE principal_id = $1 ORDER BY n`, principal)
	for rows.Next() {
		var h []byte
		must(t, rows.Scan(&h))
		hashes = append(hashes, h)
	}
	if got := hashOf(hashes[len(hashes)-1]); !consent.SameHash(got, prev) {
		t.Fatalf("stored hash column %v, want %v", *got, *prev)
	}
}

// TestAppendDifferentPrincipalsRunConcurrently: while one append holds its principal inside
// its transaction, appends to other principals complete. Two transactions are in flight at once,
// whatever the machine's speed. [design section 11]
func TestAppendDifferentPrincipalsRunConcurrently(t *testing.T) {
	s := newStore(t)
	appendEvent(t, s, "held", eventOf(consent.Given, "marketing"))

	inside, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- s.Append(context.Background(), "held", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
			close(inside)
			<-release
			return writeSet(t, p, eventOf(consent.Given, "marketing")), nil
		})
	}()
	<-inside

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 10 {
			appendEvent(t, s, fmt.Sprintf("other-%d", i), eventOf(consent.Given, "marketing"))
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("appends to other principals did not complete while one principal was held")
	}
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
}

func TestAppendRejectsBrokenChain(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	appendEvent(t, s, "p1", eventOf(consent.Given, "marketing"))
	bad := func(mutate func(ws *store.WriteSet)) error {
		return s.Append(ctx, "p1", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
			ws := writeSet(t, p, eventOf(consent.Withdrawn, "marketing"))
			mutate(ws)
			return ws, nil
		})
	}
	cases := map[string]func(ws *store.WriteSet){
		"wrong n":    func(ws *store.WriteSet) { ws.Events[0].N++ },
		"wrong prev": func(ws *store.WriteSet) { ws.Events[0].Prev = nil },
		"wrong head": func(ws *store.WriteSet) {
			h := consent.Hash("sha256:" + strings.Repeat("0", 64))
			ws.Principal.Head = &h
		},
		"wrong count":  func(ws *store.WriteSet) { ws.Principal.N++ },
		"missing head": func(ws *store.WriteSet) { ws.Principal.Head = nil },
	}
	for name, mutate := range cases {
		if err := bad(mutate); !errors.Is(err, ErrChain) {
			t.Errorf("%s: %v, want ErrChain", name, err)
		}
	}
	verifyChain(t, s, "p1", 1)
}

func TestAppendNilWriteSetCommitsNothing(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	called := false
	must(t, s.Append(ctx, "ghost", func(p *consent.Principal, rows []consent.Consent) (*store.WriteSet, error) {
		called = true
		if p.N != 0 || p.Head != nil || len(rows) != 0 {
			t.Errorf("new principal locked with state %+v, rows %d", p, len(rows))
		}
		return nil, nil
	}))
	if !called {
		t.Fatal("fn not called")
	}
	p, err := s.Principal(ctx, "ghost")
	must(t, err)
	if p != nil {
		t.Fatalf("principal row created by a nil write set: %+v", p)
	}
	wantErr := errors.New("refused")
	if err := s.Append(ctx, "ghost", func(*consent.Principal, []consent.Consent) (*store.WriteSet, error) { return nil, wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("fn error not returned: %v", err)
	}
}

func TestAppendCommitsProjectionAndIdempotency(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	stored, err := s.Begin(ctx, "sys", "k1", []byte("h"))
	must(t, err)
	if stored != nil {
		t.Fatal("new key replayed")
	}
	at := time.Now().Truncate(time.Microsecond)
	err = s.Append(ctx, "p1", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := writeSet(t, p, eventOf(consent.Given, "marketing"))
		row := given("p1", "marketing", ws.Events[0].ID, at, 24*time.Hour)
		row.Notice = &consent.NoticeRef{ID: "n1", Version: 2, Language: "hi", Hash: "sha256:ignored"}
		row.StaleNotice = true
		ws.Upserts = []consent.Consent{row}
		ws.Principal.ChildOrWard = true
		ws.Principal.Lang = "hi"
		ws.Idempotency = &store.IdempotencyFinish{Scope: "sys", Key: "k1", RequestHash: []byte("h"), Status: 201, Body: []byte(`{"ok":true}`)}
		return ws, nil
	})
	must(t, err)

	rows, err := s.ConsentsOf(ctx, "p1")
	must(t, err)
	if len(rows) != 1 || rows[0].Base != consent.BaseGiven || !rows[0].ExpiresAt.Equal(at.Add(24*time.Hour)) || !rows[0].StaleNotice ||
		rows[0].Notice == nil || rows[0].Notice.ID != "n1" || rows[0].Notice.Version != 2 || rows[0].Notice.Language != "hi" {
		t.Fatalf("projection row: %+v", rows)
	}
	p, err := s.Principal(ctx, "p1")
	must(t, err)
	if !p.ChildOrWard || p.Lang != "hi" || p.N != 1 {
		t.Fatalf("principal: %+v", p)
	}
	stored, err = s.Begin(ctx, "sys", "k1", []byte("h"))
	must(t, err)
	if stored == nil || stored.Status != 201 || !sameJSON(t, stored.Body, `{"ok":true}`) {
		t.Fatalf("replay: %+v", stored)
	}

	// A second capture replaces the row and fn sees the prior row.
	err = s.Append(ctx, "p1", func(p *consent.Principal, prior []consent.Consent) (*store.WriteSet, error) {
		if len(prior) != 1 || prior[0].EventID != rows[0].EventID {
			t.Errorf("prior rows: %+v", prior)
		}
		ws := writeSet(t, p, eventOf(consent.Withdrawn, "marketing"))
		row := given("p1", "marketing", ws.Events[0].ID, at, 0)
		row.Base = consent.BaseWithdrawn
		ws.Upserts = []consent.Consent{row}
		return ws, nil
	})
	must(t, err)
	rows, err = s.ConsentsOf(ctx, "p1")
	must(t, err)
	if len(rows) != 1 || rows[0].Base != consent.BaseWithdrawn || !rows[0].ExpiresAt.IsZero() || rows[0].Notice != nil {
		t.Fatalf("replaced row: %+v", rows)
	}
	page, err := s.Events(ctx, "p1", 1, 10)
	must(t, err)
	if len(page) != 1 || page[0].Type != consent.Withdrawn || page[0].N != 2 {
		t.Fatalf("events after 1: %+v", page)
	}
}

func TestAppendConflictsWhenIdempotencyRowIsGone(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	_, err := s.Begin(ctx, "sys", "k1", []byte("h"))
	must(t, err)
	must(t, s.Abandon(ctx, "sys", "k1"))
	err = s.Append(ctx, "p1", func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := writeSet(t, p, eventOf(consent.Given, "marketing"))
		ws.Idempotency = &store.IdempotencyFinish{Scope: "sys", Key: "k1", RequestHash: []byte("h"), Status: 201, Body: []byte(`{}`)}
		return ws, nil
	})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("got %v, want ErrConflict", err)
	}
	if p, err := s.Principal(ctx, "p1"); err != nil || p != nil {
		t.Fatalf("the conflicting write left a principal behind: %+v %v", p, err)
	}
}
