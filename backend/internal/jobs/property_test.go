package jobs

// Property test on the consent state machine. Random sequences of captures, clock advances,
// config publishes and job runs are applied to a real engine and to a small reference model
// written from the PRD rules, not from the engine code. After every step the invariants hold:
// the engine's answer equals the model's, a check and the artefact agree, every chain verifies,
// a withdrawal is never answered valid (except where the law continues the purpose), and the
// feed sequence is dense.

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
)

const (
	offers       consent.ID = "loan-offers-sms"
	partners     consent.ID = "partner-cross-sell"
	underwriting consent.ID = "loan-underwriting"
	servicing    consent.ID = "account-servicing"

	graceDays = 30
)

var (
	choosable = []consent.ID{offers, partners, underwriting}
	// validityDays is the validity of each purpose in the example config; 0 is until withdrawn.
	validityDays = map[consent.ID]int{offers: 365, partners: 180, underwriting: 0}
	// checker is the mapped system each purpose is checked as.
	checker = map[consent.ID]consent.ID{offers: "sms-campaigns", partners: "partner-gateway", underwriting: "los", servicing: "sms-campaigns"}
	// dataToggle is the data item set a re-consent publish flips each purpose to and back from.
	dataToggle = map[consent.ID][2][]consent.ID{
		offers:       {{"mobile", "credit_bureau_score"}, {"mobile"}},
		partners:     {{"mobile"}, {"mobile", "pan"}},
		underwriting: {{"pan", "bank_statement", "credit_bureau_score"}, {"pan", "bank_statement"}},
	}
)

type kind int

const (
	none kind = iota
	given
	declined
	withdrawn
)

type rec struct {
	kind    kind
	at      time.Time
	version int
}

type pub struct {
	version   int
	reconsent bool
	at        time.Time
}

// model is the reference: what each person has chosen, and when each purpose version was published.
type model struct {
	now     time.Time
	version map[consent.ID]int
	pubs    map[consent.ID][]pub
	recs    map[string]map[consent.ID]*rec
	child   map[string]bool
	asked   map[string]bool
	toggled map[consent.ID]bool
}

type expectation struct {
	state  consent.State
	valid  bool
	basis  consent.Basis
	reason consent.Reason
	// either marks a row whose grace ended and whose validity has also run out: the lazy
	// derivation reports expired and a row the supersede job has written reports superseded.
	either bool
}

func (m *model) rec(person string, p consent.ID) *rec {
	if m.recs[person] == nil {
		m.recs[person] = map[consent.ID]*rec{}
	}
	if m.recs[person][p] == nil {
		m.recs[person][p] = &rec{}
	}
	return m.recs[person][p]
}

// supersededAt is the earliest publish of a later version that needs re-consent.
func (m *model) supersededAt(p consent.ID, version int) (time.Time, bool) {
	var at time.Time
	found := false
	for _, x := range m.pubs[p] {
		if x.version > version && x.reconsent && (!found || x.at.Before(at)) {
			at, found = x.at, true
		}
	}
	return at, found
}

// state is the visible state of one row at m.now, per the PRD lifecycle.
func (m *model) state(r *rec, p consent.ID) (consent.State, time.Time, bool) {
	switch r.kind {
	case none:
		return consent.NeverAsked, time.Time{}, false
	case declined:
		return consent.StateDeclined, time.Time{}, false
	case withdrawn:
		return consent.StateWithdrawn, time.Time{}, false
	}
	expired := false
	if d := validityDays[p]; d > 0 {
		expired = !r.at.AddDate(0, 0, d).After(m.now)
	}
	s, superseded := m.supersededAt(p, r.version)
	grace := s.AddDate(0, 0, graceDays)
	switch {
	case expired && superseded && !m.now.Before(grace):
		return consent.StateExpired, grace, true
	case expired:
		return consent.StateExpired, time.Time{}, false
	case superseded:
		return consent.StateSuperseded, grace, false
	}
	return consent.Active, time.Time{}, false
}

// nextBoundary is the earliest future expiry or grace end of any row, where the answer changes.
func (m *model) nextBoundary() (time.Time, bool) {
	var next time.Time
	consider := func(t time.Time) {
		if t.After(m.now) && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	for _, byPurpose := range m.recs {
		for p, r := range byPurpose {
			if r.kind != given {
				continue
			}
			if d := validityDays[p]; d > 0 {
				consider(r.at.AddDate(0, 0, d))
			}
			if s, ok := m.supersededAt(p, r.version); ok {
				consider(s.AddDate(0, 0, graceDays))
			}
		}
	}
	return next, !next.IsZero()
}

func (m *model) expect(person string, p consent.ID) expectation {
	if p == servicing {
		return expectation{state: consent.Active, valid: true, basis: consent.ValidByLegitimateUse}
	}
	var r rec
	if x := m.recs[person][p]; x != nil {
		r = *x
	}
	state, grace, either := m.state(&r, p)
	e := expectation{state: state, either: either}
	switch {
	case m.child[person]:
		e.reason = consent.ReasonChildBarred
	case state == consent.Active:
		e.valid, e.basis = true, consent.ValidByConsent
	case state == consent.StateSuperseded && m.now.Before(grace):
		e.valid, e.basis = true, consent.ValidByConsent
	case state == consent.StateWithdrawn && p == underwriting:
		e.valid, e.basis = true, consent.ValidByLaw
	default:
		e.reason = consent.Reason(state)
	}
	return e
}

type world struct {
	t       *testing.T
	r       *rig
	m       *model
	file    *config.File
	content *config.Content
	keys    *sign.Set
	rng     *rand.Rand
	trace   []string
}

func newWorld(t *testing.T, seed int64) *world {
	t.Helper()
	r := newRig(t)
	content, err := config.LoadContent("../../content")
	if err != nil {
		t.Fatal(err)
	}
	file, err := config.Load("../../examples/lending/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	start := *r.clock
	m := &model{
		now:     start,
		version: map[consent.ID]int{},
		pubs:    map[consent.ID][]pub{},
		recs:    map[string]map[consent.ID]*rec{},
		child:   map[string]bool{},
		asked:   map[string]bool{},
		toggled: map[consent.ID]bool{},
	}
	for _, p := range file.Purposes {
		m.version[p.ID] = p.Version
		m.pubs[p.ID] = append(m.pubs[p.ID], pub{version: p.Version, reconsent: p.NeedsReconsent, at: start})
	}
	return &world{
		t: t, r: r, m: m, file: file, content: content, rng: rand.New(rand.NewSource(seed)),
		keys: &sign.Set{Keys: []sign.JWK{sign.PublicJWK(r.eng.Signer.Public(), start.Add(-time.Hour), nil)}},
	}
}

func (w *world) fail(format string, args ...any) {
	w.t.Helper()
	w.t.Fatalf("%s\nsteps so far:\n  %s", fmt.Sprintf(format, args...), strings.Join(w.trace, "\n  "))
}

func (w *world) noticeRef() *consent.NoticeRef {
	n, ok := w.r.eng.Config.Notice("onboarding", 0)
	if !ok {
		w.fail("no current notice")
	}
	return &consent.NoticeRef{ID: n.ID, Version: n.Version, Language: consent.English, Hash: n.Texts[consent.English].Hash}
}

// step applies one random operation to the engine and the model.
func (w *world) step() {
	switch n := w.rng.Intn(100); {
	case n < 45:
		w.capture()
	case n < 65:
		w.advance()
	case n < 80:
		w.publish()
	default:
		w.runJobs()
	}
}

var people = []string{"ALICE", "BOB", "KID"}

func (w *world) capture() {
	person := people[w.rng.Intn(len(people))]
	var choices []engine.ChoiceReq
	var chosen []consent.ID
	for _, p := range choosable {
		if w.rng.Intn(2) == 0 {
			continue
		}
		c := consent.Accept
		if w.rng.Intn(3) == 0 {
			c = consent.Decline
		}
		choices = append(choices, engine.ChoiceReq{Purpose: p, Choice: c})
		chosen = append(chosen, p)
	}
	if len(choices) == 0 {
		return
	}
	req := engine.Capture{Principal: person, Channel: "app", Method: consent.MethodScreen, Notice: w.noticeRef(), Choices: choices}
	isKid := person == "KID"
	if isKid {
		yes := true
		req.ChildOrWard = &yes
		req.Actor = consent.Actor{Type: consent.ActorGuardian, ID: "PARENT"}
	} else {
		req.Actor = consent.Actor{Type: consent.ActorPrincipal}
	}
	w.trace = append(w.trace, fmt.Sprintf("%s capture %s %v", w.m.now.Format("2006-01-02T15"), person, choices))
	_, err := w.r.eng.Capture(context.Background(), engine.Caller{System: "mobile-app"}, req)

	acceptsAny := slices.ContainsFunc(choices, func(c engine.ChoiceReq) bool { return c.Choice == consent.Accept })
	if isKid && acceptsAny {
		var refusal *engine.ErrRefused
		if !errors.As(err, &refusal) {
			w.fail("a guardian accept of a purpose barred for children was not refused: %v", err)
		}
		return
	}
	if err != nil {
		w.fail("capture: %v", err)
	}
	w.m.asked[person] = true
	if isKid {
		w.m.child[person] = true
	}
	for i, p := range chosen {
		state, _, _ := w.m.state(w.m.rec(person, p), p)
		rec := w.m.rec(person, p)
		switch {
		case choices[i].Choice == consent.Accept:
			*rec = recOf(given, w.m.now, w.m.version[p])
		case state == consent.Active:
			rec.kind = withdrawn
		default:
			rec.kind = declined
		}
	}
}

func recOf(k kind, at time.Time, version int) rec { return rec{kind: k, at: at, version: version} }

func (w *world) advance() {
	hours := time.Duration(w.rng.Intn(24*90)) * time.Hour
	if w.rng.Intn(8) == 0 {
		hours = time.Duration(24*(100+w.rng.Intn(300))) * time.Hour
	}
	if next, ok := w.m.nextBoundary(); ok && w.rng.Intn(2) == 0 {
		hours = next.Add(time.Duration(w.rng.Intn(3)-1) * time.Hour).Sub(w.m.now)
		hours = max(hours, 0)
	}
	w.trace = append(w.trace, fmt.Sprintf("advance %s", hours))
	w.r.advance(hours)
	w.m.now = *w.r.clock
}

// publish changes one purpose: its data items with re-consent required, or whether it is mandatory
// without. Either way the purpose and notice versions go up.
func (w *world) publish() {
	p := choosable[w.rng.Intn(len(choosable))]
	reconsent := w.rng.Intn(3) != 0
	var def *consent.Purpose
	for i := range w.file.Purposes {
		if w.file.Purposes[i].ID == p {
			def = &w.file.Purposes[i]
		}
	}
	if reconsent {
		w.m.toggled[p] = !w.m.toggled[p]
		toggle := 0
		if w.m.toggled[p] {
			toggle = 1
		}
		def.DataItems = dataToggle[p][toggle]
	} else {
		def.Mandatory = !def.Mandatory
	}
	def.NeedsReconsent = reconsent
	def.Version++
	w.m.version[p] = def.Version
	w.file.Notices[0].Version++
	w.m.pubs[p] = append(w.m.pubs[p], pub{version: def.Version, reconsent: reconsent, at: w.m.now})
	w.trace = append(w.trace, fmt.Sprintf("publish %s v%d reconsent=%v", p, def.Version, reconsent))
	w.r.publish(w.content, func(f *config.File) { *f = *w.file })
}

// runJobs runs the leader's jobs once. They change stored state, never what a check answers.
func (w *world) runJobs() {
	w.trace = append(w.trace, "jobs")
	ctx := context.Background()
	for _, job := range []func(context.Context) error{w.r.run.sequence, w.r.run.expire, w.r.run.grace, w.r.run.remind, w.r.run.sequence} {
		if err := job(ctx); err != nil {
			w.fail("job: %v", err)
		}
	}
}

// verify checks every invariant against the engine's current answers.
func (w *world) verify() {
	w.t.Helper()
	ctx := context.Background()
	for _, person := range append(slices.Clone(people), "NOBODY") {
		for _, p := range append(slices.Clone(choosable), servicing) {
			want := w.m.expect(person, p)
			res, err := w.r.eng.Check(ctx, engine.Caller{System: checker[p]}, []string{person}, []consent.ID{p})
			if err != nil || len(res) != 1 {
				w.fail("check %s %s: %v", person, p, err)
			}
			got := res[0]
			if got.Valid != want.valid || got.Basis != want.basis || got.Reason != want.reason && (!want.either || got.Reason != consent.ReasonSuperseded) {
				w.fail("%s %s at %s: check %+v, model %+v", person, p, w.m.now.Format(time.RFC3339), got, want)
			}
			art, err := w.r.eng.Artefact(ctx, person)
			if err != nil {
				w.fail("artefact %s: %v", person, err)
			}
			entry, listed := art.Purposes[p]
			if w.m.recs[person][p] == nil && p != servicing {
				// Never asked: the artefact lists only purposes with a row or on legitimate use, so it
				// has no entry, and the check must not have answered valid.
				if listed || got.Valid {
					w.fail("%s %s never asked: artefact entry %+v, check %+v", person, p, entry, got)
				}
				continue
			}
			if entry.Valid != got.Valid || entry.Basis != got.Basis || entry.Reason != got.Reason {
				w.fail("%s %s: artefact %+v disagrees with check %+v", person, p, entry, got)
			}
			stateOK := entry.State == want.state || want.either && entry.State == consent.StateSuperseded
			if !stateOK {
				w.fail("%s %s: artefact state %s, model %s", person, p, entry.State, want.state)
			}
			if r := w.m.recs[person][p]; r != nil && r.kind == withdrawn && p != underwriting && got.Valid {
				w.fail("%s %s: answered valid after withdrawal", person, p)
			}
		}
		w.verifyChain(person)
	}
	w.verifyFeed()
}

// verifyChain exports and verifies the person's evidence with all seven checks.
func (w *world) verifyChain(person string) {
	w.t.Helper()
	ctx := context.Background()
	art, err := w.r.eng.Artefact(ctx, person)
	if err != nil {
		w.fail("artefact %s: %v", person, err)
	}
	events, err := w.r.st.AllEvents(ctx, person)
	if err != nil {
		w.fail("events %s: %v", person, err)
	}
	doc, err := evidence.Export(art, events, w.r.eng.Config.Versions(), nil)
	if err != nil {
		w.fail("export %s: %v", person, err)
	}
	if err := evidence.Sign(doc, w.r.eng.Signer); err != nil {
		w.fail("sign %s: %v", person, err)
	}
	if rep := evidence.Verify(doc, w.keys); !rep.OK {
		w.fail("chain of %s fails verification: %+v", person, rep.Failures)
	}
}

// verifyFeed reads the whole feed and expects sequence numbers 1..head with no gap.
func (w *world) verifyFeed() {
	w.t.Helper()
	ctx := context.Background()
	if err := w.r.run.sequence(ctx); err != nil {
		w.fail("sequence: %v", err)
	}
	filter := store.FeedFilter{Purposes: append(slices.Clone(choosable), servicing), ToSystem: "notifier"}
	var seen []int64
	cursor := int64(0)
	for {
		items, next, head, err := w.r.st.Read(ctx, cursor, 0, filter)
		if err != nil {
			w.fail("feed: %v", err)
		}
		for _, it := range items {
			seen = append(seen, it.Seq)
		}
		if next >= head {
			if int64(len(seen)) != head {
				w.fail("feed has %d visible events but head %d", len(seen), head)
			}
			break
		}
		cursor = next
	}
	for i, s := range seen {
		if s != int64(i)+1 {
			w.fail("feed sequence gap: position %d holds %d", i+1, s)
		}
	}
}

func TestStateMachineProperties(t *testing.T) {
	sequences, steps := 40, 30
	if testing.Short() {
		sequences = 8
	}
	for seed := int64(1); seed <= int64(sequences); seed++ {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			w := newWorld(t, seed)
			for range steps {
				w.step()
				w.verify()
			}
		})
	}
}
