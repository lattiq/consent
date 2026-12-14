package jobs

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/memstore"
)

// rig is a runner and engine sharing one store and one controllable clock.
type rig struct {
	t     *testing.T
	st    *memstore.Store
	eng   *engine.Engine
	run   *Runner
	clock *time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	start := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	clock := &start
	now := func() time.Time { return *clock }
	st := memstore.New()
	st.Now = now
	signer, jwk, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddSigningKey(ctx, store.SigningKey{KID: signer.KID(), PublicKey: signer.Public(), CreatedAt: jwk.CreatedAt}); err != nil {
		t.Fatal(err)
	}
	history, err := config.NewHistory(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	content, err := config.LoadContent("../../content")
	if err != nil {
		t.Fatal(err)
	}
	eng := &engine.Engine{Store: st, Config: history, Signer: signer, Now: now, Labels: content.Labels}
	r := &rig{t: t, st: st, eng: eng, clock: clock,
		run: &Runner{Store: st, Engine: eng, Now: now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	r.publish(content, func(*config.File) {})
	return r
}

// publish renders the lending example after mutate and publishes it as the next version.
func (r *rig) publish(content *config.Content, mutate func(*config.File)) {
	r.t.Helper()
	f, err := config.Load("../../examples/lending/config.yaml")
	if err != nil {
		r.t.Fatal(err)
	}
	mutate(f)
	b, findings, err := config.Render(f, "../../examples/lending", content)
	if err != nil || len(findings) > 0 {
		r.t.Fatalf("render: %v %v", err, findings)
	}
	prev := 0
	if cur := r.eng.Config.Current(); cur != nil {
		prev = cur.Number
	}
	if _, findings, err := r.eng.Publish(context.Background(), engine.Caller{Subject: "test"}, prev, *b); err != nil || len(findings) > 0 {
		r.t.Fatalf("publish: %v %v", err, findings)
	}
}

// accept records an app acceptance of loan-offers-sms by principal against the current notice.
func (r *rig) accept(principal string) {
	r.t.Helper()
	n, ok := r.eng.Config.Notice("onboarding", 0)
	if !ok {
		r.t.Fatal("no notice")
	}
	ref := consent.NoticeRef{ID: n.ID, Version: n.Version, Language: consent.English, Hash: n.Texts[consent.English].Hash}
	_, err := r.eng.Capture(context.Background(), engine.Caller{System: "mobile-app"}, engine.Capture{
		Principal: principal, Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen,
		Notice: &ref, Choices: []engine.ChoiceReq{{Purpose: "loan-offers-sms", Choice: consent.Accept}},
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) advance(d time.Duration) { *r.clock = r.clock.Add(d) }

func (r *rig) events(principal string) []consent.Event {
	r.t.Helper()
	evs, err := r.st.AllEvents(context.Background(), principal)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

func (r *rig) count(typ consent.EventType) int {
	n := 0
	for _, ev := range r.events("P-1") {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

func TestSequenceFillsTheFeed(t *testing.T) {
	r := newRig(t)
	r.accept("P-1")
	r.accept("P-2")
	if err := r.run.sequence(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, _, head, err := r.st.Read(context.Background(), 0, 100, store.FeedFilter{Purposes: []consent.ID{"loan-offers-sms"}})
	if err != nil {
		t.Fatal(err)
	}
	if head < 3 || len(items) < 2 {
		t.Errorf("feed head %d, %d items", head, len(items))
	}
}

func TestExpire(t *testing.T) {
	r := newRig(t)
	r.accept("P-1")
	ctx := context.Background()
	if err := r.run.expire(ctx); err != nil || r.count(consent.Expired) != 0 {
		t.Fatalf("expired too early: %v", err)
	}
	r.advance(366 * 24 * time.Hour)
	if err := r.run.expire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.run.expire(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.count(consent.Expired); got != 1 {
		t.Errorf("expired events: %d, want exactly 1 after two runs", got)
	}
}

func TestGraceStampsThenSupersedes(t *testing.T) {
	r := newRig(t)
	content, err := config.LoadContent("../../content")
	if err != nil {
		t.Fatal(err)
	}
	r.accept("P-1")
	r.advance(24 * time.Hour)
	r.publish(content, func(f *config.File) {
		for i := range f.Purposes {
			if f.Purposes[i].ID == "loan-offers-sms" {
				f.Purposes[i].Version = 4
				f.Purposes[i].DataItems = append(f.Purposes[i].DataItems, "pan")
				f.Purposes[i].NeedsReconsent = true
			}
		}
		f.Notices[0].Version = 6
	})
	ctx := context.Background()
	if err := r.run.grace(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _ := r.st.ConsentsOf(ctx, "P-1")
	want := r.clock.AddDate(0, 0, 30)
	if len(rows) != 1 || !rows[0].GraceEnds.Equal(want) {
		t.Fatalf("grace_ends %v, want %v (publish time plus 30 days)", rows[0].GraceEnds, want)
	}
	if r.count(consent.Superseded) != 0 {
		t.Fatal("superseded while still in grace")
	}
	r.advance(31 * 24 * time.Hour)
	for range 2 {
		if err := r.run.grace(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.count(consent.Superseded); got != 1 {
		t.Errorf("superseded events: %d, want 1", got)
	}
}

func TestRemind(t *testing.T) {
	r := newRig(t)
	r.accept("P-1")
	ctx := context.Background()
	if err := r.run.remind(ctx); err != nil || r.count(consent.Message) != 1 { // the consent_given message
		t.Fatalf("early: %v, %d messages", err, r.count(consent.Message))
	}
	r.advance(340 * 24 * time.Hour) // within 30 days of the 365 day expiry
	for range 2 {
		if err := r.run.remind(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reminders := 0
	for _, ev := range r.events("P-1") {
		if ev.Type == consent.Message && ev.Template == consent.TemplateExpiryReminder {
			reminders++
		}
	}
	if reminders != 1 {
		t.Errorf("expiry reminders: %d, want 1", reminders)
	}
}

func TestDigestAnchorsTheClosedDay(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.accept("P-1")
	if _, err := r.eng.Check(ctx, engine.Caller{System: "sms-campaigns"}, []string{"P-1"}, []consent.ID{"loan-offers-sms"}); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)

	r.run.Now = func() time.Time { return day.Add(24*time.Hour + 30*time.Minute) } // closed, but inside the margin
	if err := r.run.digest(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.st.HasDigest(ctx, day); ok {
		t.Error("digested a day inside the margin")
	}
	r.run.Now = func() time.Time { return day.Add(24*time.Hour + 90*time.Minute) }
	for range 2 {
		if err := r.run.digest(ctx); err != nil {
			t.Fatal(err)
		}
	}
	events, _ := r.st.AllEvents(ctx, consent.FiduciaryChain)
	var digests []consent.Event
	for _, ev := range events {
		if ev.Type == consent.ChecksDigest && ev.Day == "2026-03-10" {
			digests = append(digests, ev)
		}
	}
	if len(digests) != 1 || digests[0].Count == nil || *digests[0].Count != 1 {
		t.Errorf("digest events for the day: %+v", digests)
	}
}

// digestDays lists the days of the checks_digest events on the fiduciary chain, in chain order.
func (r *rig) digestDays() []string {
	var days []string
	for _, ev := range r.events(consent.FiduciaryChain) {
		if ev.Type == consent.ChecksDigest {
			days = append(days, ev.Day)
		}
	}
	return days
}

// checkOnce logs one check at the rig clock and moves the clock a day on.
func (r *rig) checkOnce() {
	r.t.Helper()
	if _, err := r.eng.Check(context.Background(), engine.Caller{System: "sms-campaigns"}, []string{"P-1"}, []consent.ID{"loan-offers-sms"}); err != nil {
		r.t.Fatal(err)
	}
	r.advance(24 * time.Hour)
}

func TestDigestBackfillsMissedDays(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.accept("P-1")
	for range 9 {
		r.checkOnce() // 2026-03-10 to 2026-03-18, one check each
	}
	r.run.Now = func() time.Time { return time.Date(2026, 3, 20, 1, 30, 0, 0, time.UTC) } // latest closed day: 03-19, no checks
	days := func(want ...string) {
		t.Helper()
		if got := r.digestDays(); !slices.Equal(got, want) {
			t.Fatalf("digests %v, want %v", got, want)
		}
	}
	if err := r.run.digest(ctx); err != nil {
		t.Fatal(err)
	}
	days("2026-03-10", "2026-03-11", "2026-03-12", "2026-03-13", "2026-03-14", "2026-03-15", "2026-03-16", "2026-03-19")
	if err := r.run.digest(ctx); err != nil {
		t.Fatal(err)
	}
	days("2026-03-10", "2026-03-11", "2026-03-12", "2026-03-13", "2026-03-14", "2026-03-15", "2026-03-16", "2026-03-19", "2026-03-17", "2026-03-18")
	if err := r.run.digest(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(r.digestDays()); got != 10 {
		t.Fatalf("a third run appended %d more digests; empty days must stay undigested", got-10)
	}
}

func TestDigestBackfillStopsAtTheLookback(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.accept("P-1")
	r.checkOnce() // 2026-03-10
	r.advance(time.Duration(DigestLookback) * 24 * time.Hour)
	r.checkOnce() // 2026-06-09
	r.run.Now = func() time.Time { return *r.clock }
	if err := r.run.digest(ctx); err != nil {
		t.Fatal(err)
	}
	days := r.digestDays()
	if slices.Contains(days, "2026-03-10") || !slices.Contains(days, "2026-06-09") {
		t.Fatalf("digests %v: want the day inside the lookback and not the one outside", days)
	}
}

func TestStatsPurgePartition(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.accept("P-1")
	if err := r.run.stats(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := r.st.LatestStats(ctx)
	if err != nil || s.ConfigVersion != 1 || s.Purposes["loan-offers-sms"].ByState[consent.Active] != 1 {
		t.Fatalf("stats %+v, %v", s, err)
	}
	if err := r.run.partition(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := r.st.Begin(ctx, "system:a", "old", []byte("h")); err != nil {
		t.Fatal(err)
	}
	if err := r.run.purge(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Begin(ctx, "system:a", "old", []byte("h")); err != store.ErrInProgress {
		t.Errorf("a fresh key was purged: %v", err)
	}
	r.advance(IdempotencyTTL + time.Hour)
	if err := r.run.purge(ctx); err != nil {
		t.Fatal(err)
	}
	if stored, err := r.st.Begin(ctx, "system:a", "old", []byte("h")); err != nil || stored != nil {
		t.Errorf("an expired key survived: %v %v", stored, err)
	}
}

func TestDrainStopsOnFailureAndCap(t *testing.T) {
	ctx := context.Background()
	calls := 0
	if err := drain(ctx, func() (int, error) { calls++; return Batch, nil }); err != nil || calls != MaxBatches {
		t.Errorf("full batches: %d calls, %v", calls, err)
	}
	calls = 0
	boom := context.DeadlineExceeded
	if err := drain(ctx, func() (int, error) { calls++; return Batch, boom }); err != boom || calls != 1 {
		t.Errorf("failing batch: %d calls, %v", calls, err)
	}
	calls = 0
	if err := drain(ctx, func() (int, error) { calls++; return 3, nil }); err != nil || calls != 1 {
		t.Errorf("short batch: %d calls, %v", calls, err)
	}
}

type recorder struct {
	mu   sync.Mutex
	runs map[string]int
	lead []bool
}

func (c *recorder) JobRun(job string, _ time.Duration, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.runs[job]++
	}
}

func (c *recorder) Leader(held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lead = append(c.lead, held)
}

func (c *recorder) snapshot() (map[string]int, []bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	runs := map[string]int{}
	for k, v := range c.runs {
		runs[k] = v
	}
	return runs, append([]bool(nil), c.lead...)
}

func TestRunLeadsOnceAndStopsCleanly(t *testing.T) {
	r := newRig(t)
	r.accept("P-1")
	a, b := &recorder{runs: map[string]int{}}, &recorder{runs: map[string]int{}}
	first := *r.run
	first.Recorder = a
	second := *r.run
	second.Recorder = b

	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _ = first.Run(ctx) })
	waitFor(t, func() bool { runs, _ := a.snapshot(); return len(runs) == 8 })
	wg.Go(func() { _ = second.Run(ctx) })
	time.Sleep(300 * time.Millisecond)
	if runs, lead := b.snapshot(); len(runs) != 0 || len(lead) != 0 {
		t.Errorf("a second instance ran jobs while the first led: %v %v", runs, lead)
	}
	items, _, head, _ := r.st.Read(ctx, 0, 100, store.FeedFilter{})
	if head == 0 || len(items) == 0 {
		t.Error("the leader did not sequence the feed")
	}
	stop()
	wg.Wait()
	if _, lead := a.snapshot(); len(lead) != 2 || !lead[0] || lead[1] {
		t.Errorf("leader signals %v, want [true false]", lead)
	}
	if lease, release, _ := r.st.TryLead(context.Background()); lease == nil {
		t.Error("the lock was not released on shutdown")
	} else {
		release()
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition not reached in 5s")
}

func TestDrainStopsAfterTheBatchInFlightWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := drain(ctx, func() (int, error) {
		calls++
		cancel()
		return Batch, nil
	})
	if err != nil || calls != 1 {
		t.Errorf("%d batches after cancel, %v; want 1", calls, err)
	}
}

// lossy is a store whose leader lock can be lost, as when its connection dies.
type lossy struct {
	*memstore.Store
	lose chan func()
}

func (l *lossy) TryLead(ctx context.Context) (context.Context, func(), error) {
	lease, release, err := l.Store.TryLead(ctx)
	if lease == nil {
		return nil, release, err
	}
	lease, lose := context.WithCancel(lease)
	l.lose <- lose
	return lease, func() { lose(); release() }, nil
}

func TestLostLeaseStopsLeading(t *testing.T) {
	r := newRig(t)
	st := &lossy{Store: r.st, lose: make(chan func(), 1)}
	rec := &recorder{runs: map[string]int{}}
	run := *r.run
	run.Store, run.Recorder = st, rec

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = run.Run(ctx); close(done) }()
	lose := <-st.lose
	waitFor(t, func() bool { runs, _ := rec.snapshot(); return len(runs) == 8 })
	lose()
	waitFor(t, func() bool { _, lead := rec.snapshot(); return len(lead) == 2 && lead[0] && !lead[1] })
	if lease, release, _ := r.st.TryLead(context.Background()); lease == nil {
		t.Error("the lock was not released after the lease was lost")
	} else {
		release()
	}
	stop()
	<-done
}

func TestPanickingJobIsReportedAndRunAgain(t *testing.T) {
	r := newRig(t)
	var logs bytes.Buffer
	r.run.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	rec := &countRecorder{}
	r.run.Recorder = rec
	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	go func() {
		defer cancel()
		for rec.errors() < 1 {
			time.Sleep(time.Millisecond)
		}
	}()
	r.run.loop(ctx, "boom", time.Millisecond, func(context.Context) error {
		runs++
		panic("kaboom")
	})
	if runs < 1 || rec.errors() < 1 {
		t.Fatalf("runs=%d errors=%d", runs, rec.errors())
	}
	for _, want := range []string{`"level":"ERROR"`, `"msg":"jobs.Runner job errored"`, "job boom panicked: kaboom"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %s: %s", want, logs.String())
		}
	}
}

type countRecorder struct {
	mu sync.Mutex
	n  int
}

func (c *countRecorder) JobRun(_ string, _ time.Duration, err error) {
	if err != nil {
		c.mu.Lock()
		c.n++
		c.mu.Unlock()
	}
}
func (c *countRecorder) Leader(bool) {}
func (c *countRecorder) errors() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
