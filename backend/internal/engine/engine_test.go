package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/jcs"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/memstore"
)

const (
	exampleDir = "../../examples/lending"
	contentDir = "../../content"

	offers       consent.ID = "loan-offers-sms"
	underwriting consent.ID = "loan-underwriting"
	servicing    consent.ID = "account-servicing"
	partners     consent.ID = "partner-cross-sell"
	notifier     consent.ID = "notifier"
	sms          consent.ID = "sms-campaigns"
)

var (
	t0     = time.Date(2026, 10, 8, 10, 0, 0, 0, time.FixedZone("IST", 5*3600+1800))
	admin  = engine.Caller{Subject: "admin@acme", Roles: []string{"administrator"}}
	app    = engine.Caller{System: "mobile-app", Scopes: []string{"capture"}}
	smsK   = engine.Caller{System: sms, Scopes: []string{"check", "feed"}}
	teller = engine.Caller{Subject: "OP-117", Roles: []string{"operator"}}
)

// fixture is one install: a memstore, a history, a signer and a clock the test moves.
type fixture struct {
	t       *testing.T
	ctx     context.Context
	st      *memstore.Store
	e       *engine.Engine
	now     time.Time
	keys    *sign.Set
	content *config.Content
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	signer, jwk, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	jwk.CreatedAt = t0.Add(-time.Hour)
	content, err := config.LoadContent(contentDir)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, ctx: context.Background(), st: memstore.New(), now: t0, keys: &sign.Set{Keys: []sign.JWK{jwk}}, content: content}
	f.st.Now = func() time.Time { return f.now }
	f.e = &engine.Engine{Store: f.st, Config: config.NewHistoryFrom(), Signer: signer, Now: func() time.Time { return f.now }, Labels: content.Labels}
	f.publish(f.file(), 0)
	return f
}

func (f *fixture) file() *config.File {
	f.t.Helper()
	file, err := config.Load(filepath.Join(exampleDir, "config.yaml"))
	if err != nil {
		f.t.Fatal(err)
	}
	return file
}

func (f *fixture) bundle(file *config.File) config.Bundle {
	f.t.Helper()
	b, findings, err := config.Render(file, exampleDir, f.content)
	if err != nil || len(findings) > 0 {
		f.t.Fatalf("render: %v %+v", err, findings)
	}
	return *b
}

func (f *fixture) publish(file *config.File, previous int) *config.Version {
	f.t.Helper()
	v, findings, err := f.e.Publish(f.ctx, admin, previous, f.bundle(file))
	if err != nil || len(findings) > 0 {
		f.t.Fatalf("publish: %v %+v", err, findings)
	}
	return v
}

func (f *fixture) noticeRef(lang consent.Language) *consent.NoticeRef {
	n, ok := f.e.Config.Notice("onboarding", 0)
	if !ok {
		f.t.Fatal("no current notice")
	}
	return &consent.NoticeRef{ID: n.ID, Version: n.Version, Language: lang, Hash: n.Texts[lang].Hash}
}

func (f *fixture) capture(c engine.Caller, req engine.Capture) *engine.Captured {
	f.t.Helper()
	out, err := f.e.Capture(f.ctx, c, req)
	if err != nil {
		f.t.Fatalf("capture: %v", err)
	}
	return out
}

func accept(p consent.ID) engine.ChoiceReq {
	return engine.ChoiceReq{Purpose: p, Choice: consent.Accept}
}
func decline(p consent.ID) engine.ChoiceReq {
	return engine.ChoiceReq{Purpose: p, Choice: consent.Decline}
}

func (f *fixture) appCapture(principal string, choices ...engine.ChoiceReq) engine.Capture {
	return engine.Capture{Principal: principal, Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: choices}
}

func refused(t *testing.T, err error, want ...string) []engine.Refusal {
	t.Helper()
	var r *engine.ErrRefused
	if !errors.As(err, &r) {
		t.Fatalf("want refusal %v, got %v", want, err)
	}
	var got []string
	for _, x := range r.Refusals {
		got = append(got, x.Code)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("refusals %v, want %v", got, want)
	}
	return r.Refusals
}

func invalid(t *testing.T, err error, code string) {
	t.Helper()
	var e *engine.ErrInvalid
	if !errors.As(err, &e) || e.Errors[0].Code != code {
		t.Fatalf("want invalid %s, got %v", code, err)
	}
}

func (f *fixture) verifyArtefact(a *engine.Artefact) {
	f.t.Helper()
	unsigned := *a
	unsigned.Signature = ""
	payload, err := jcs.Marshal(unsigned)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.keys.Verify(a.Signature, payload, a.AsOf); err != nil {
		f.t.Fatalf("artefact signature: %v", err)
	}
}

func TestPublish(t *testing.T) {
	f := newFixture(t)
	cur := f.e.Config.Current()
	if cur == nil || cur.Number != 1 || cur.PublishedBy != "admin@acme" || !cur.PublishedAt.Equal(t0) {
		t.Fatalf("current: %+v", cur)
	}
	events, _ := f.st.AllEvents(f.ctx, consent.FiduciaryChain)
	if len(events) != 1 || events[0].Type != consent.ConfigPublished || events[0].Version != 1 || events[0].Hash != cur.Hash || events[0].By != "admin@acme" || events[0].N != 1 || events[0].Prev != nil {
		t.Fatalf("config_published event: %+v", events)
	}
	stored, err := f.st.Versions(f.ctx)
	if err != nil || len(stored) != 1 || stored[0].Hash != cur.Hash {
		t.Fatalf("stored versions: %v %v", stored, err)
	}
	if _, _, err := f.e.Publish(f.ctx, admin, 0, f.bundle(f.file())); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale previous: %v", err)
	}
	bad := f.file()
	bad.Purposes[0].DataItems = []consent.ID{"pan"}
	_, findings, err := f.e.Publish(f.ctx, admin, 1, f.bundle(bad))
	if err != nil || len(findings) == 0 || !strings.HasPrefix(findings[0].Path, "/purposes/0") {
		t.Fatalf("invalid bundle: %v %+v", err, findings)
	}
	next := f.file()
	next.Purposes[3].Mandatory = true
	next.Purposes[3].Version = 2
	next.Notices[0].Version = 6
	f.now = f.now.Add(time.Hour)
	v2 := f.publish(next, 1)
	if v2.Number != 2 || f.e.Config.Current().Number != 2 {
		t.Fatal("second publish")
	}
	events, _ = f.st.AllEvents(f.ctx, consent.FiduciaryChain)
	if len(events) != 2 || events[1].N != 2 || events[1].Prev == nil {
		t.Fatal("chain '' continues")
	}
}

func TestCaptureGiven(t *testing.T) {
	f := newFixture(t)
	idem := &engine.Idem{Scope: "mobile-app", Key: "k1", RequestHash: []byte{1}}
	if s, err := f.st.Begin(f.ctx, idem.Scope, idem.Key, idem.RequestHash); s != nil || err != nil {
		t.Fatal("begin")
	}
	req := f.appCapture("CUST-1", accept(underwriting), accept(offers), decline(partners))
	req.Custom = consent.Custom{"branch_code": "PUN-04", "n": 3}
	req.Idem = idem
	out := f.capture(app, req)

	if len(out.Events) != 3 {
		t.Fatalf("events: %d", len(out.Events))
	}
	types := map[consent.ID]consent.EventType{}
	for _, ev := range out.Events {
		types[ev.Purpose] = ev.Type
		if ev.System != "mobile-app" || ev.ConfigVersion != 1 || ev.Notice == nil || ev.Notice.Version != 5 || *ev.ChildOrWard || *ev.Preselected || *ev.StaleNotice || ev.Custom["branch_code"] != "PUN-04" || ev.RecordedBy != nil || ev.Actor.Type != consent.ActorPrincipal {
			t.Fatalf("event: %+v", ev)
		}
	}
	if types[underwriting] != consent.Given || types[offers] != consent.Given || types[partners] != consent.Declined {
		t.Fatalf("types: %v", types)
	}
	chain, _ := f.st.AllEvents(f.ctx, "CUST-1")
	if len(chain) != 6 {
		t.Fatalf("chain has %d events, want 3 consent + 3 message", len(chain))
	}
	for i, ev := range chain {
		if ev.N != int64(i+1) || (i == 0) != (ev.Prev == nil) {
			t.Fatalf("chain position %d: %+v", i, ev)
		}
		if i > 0 {
			h, _ := consent.EventHash(chain[i-1])
			if *ev.Prev != h {
				t.Fatalf("prev link broken at %d", i)
			}
		}
	}
	msg := chain[1]
	if msg.Type != consent.Message || msg.ToSystem != notifier || msg.Template != consent.TemplateConsentGiven || msg.Event != chain[0].ID || msg.Language != "en" || msg.Purpose != underwriting || !strings.Contains(msg.Text, "Loan underwriting") || !strings.Contains(msg.Text, "https://acme-lending.example/consent") {
		t.Fatalf("message: %+v", msg)
	}
	if chain[5].Template != consent.TemplateConsentDeclined {
		t.Fatalf("decline message: %+v", chain[5])
	}

	a := out.Artefact
	f.verifyArtefact(a)
	if a.Principal != "CUST-1" || a.Chain.N != 6 || a.Chain.Head == nil || a.ConfigVersion != 1 || !a.AsOf.Equal(t0) || a.ChildOrWard {
		t.Fatalf("artefact: %+v", a)
	}
	uw := a.Purposes[underwriting]
	if uw.State != consent.Active || !uw.Valid || uw.Basis != consent.ValidByConsent || uw.Until != nil || uw.Expires != nil || uw.PurposeVersion != 1 || uw.Notice.Version != 5 || !uw.Since.Equal(t0) || uw.Channel != "app" || uw.ContinuesAfterWithdrawal == "" {
		t.Fatalf("underwriting: %+v", uw)
	}
	of := a.Purposes[offers]
	if of.State != consent.Active || !of.Until.Equal(t0.AddDate(0, 0, 365)) || !of.Expires.Equal(t0.AddDate(0, 0, 365)) || of.PurposeVersion != 3 {
		t.Fatalf("offers: %+v", of)
	}
	pc := a.Purposes[partners]
	if pc.State != consent.StateDeclined || pc.Valid || pc.Reason != consent.ReasonDeclined || !pc.ReaskAfter.Equal(t0.AddDate(0, 0, 90)) || pc.Since != nil {
		t.Fatalf("partners: %+v", pc)
	}
	sv := a.Purposes[servicing]
	if sv.State != consent.Active || !sv.Valid || sv.Basis != consent.ValidByLegitimateUse || sv.Clause != "7(a)" || sv.LegalBasis != consent.BasisLegitimateUse {
		t.Fatalf("servicing: %+v", sv)
	}

	stored, err := f.st.Begin(f.ctx, idem.Scope, idem.Key, idem.RequestHash)
	if err != nil || stored == nil || stored.Status != 201 {
		t.Fatalf("idempotent replay: %+v %v", stored, err)
	}
	var replay engine.Captured
	if err := json.Unmarshal(stored.Body, &replay); err != nil || len(replay.Events) != 3 || replay.Artefact.Chain.N != 6 || replay.Artefact.Signature != a.Signature {
		t.Fatalf("stored body: %v %s", err, stored.Body)
	}
	p, _ := f.st.Principal(f.ctx, "CUST-1")
	if p.Lang != "en" || p.N != 6 {
		t.Fatalf("principal: %+v", p)
	}
}

func TestCaptureTransitions(t *testing.T) {
	f := newFixture(t)
	f.capture(app, f.appCapture("CUST-2", accept(underwriting), accept(offers)))

	withdrawn := f.capture(app, engine.Capture{Principal: "CUST-2", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Choices: []engine.ChoiceReq{decline(offers)}})
	if withdrawn.Events[0].Type != consent.Withdrawn || withdrawn.Artefact.Purposes[offers].State != consent.StateWithdrawn || withdrawn.Artefact.Purposes[offers].Valid {
		t.Fatalf("withdraw: %+v", withdrawn.Events[0])
	}
	chain, _ := f.st.AllEvents(f.ctx, "CUST-2")
	if last := chain[len(chain)-1]; last.Template != consent.TemplateWithdrawalEffective || last.Language != "en" {
		t.Fatalf("withdrawal message: %+v", last)
	}
	if ev := f.capture(app, f.appCapture("CUST-2", accept(offers))).Events[0]; ev.Type != consent.Given {
		t.Fatalf("re-accept after withdrawal: %s", ev.Type)
	}
	renewed := f.capture(app, f.appCapture("CUST-2", accept(offers)))
	if ev := renewed.Events[0]; ev.Type != consent.Renewed {
		t.Fatalf("accept of active duration consent: %s", ev.Type)
	}
	chain, _ = f.st.AllEvents(f.ctx, "CUST-2")
	if last := chain[len(chain)-1]; last.Template != consent.TemplateConsentRenewed || !strings.Contains(last.Text, t0.AddDate(0, 0, 365).Format(engine.ExpiryDateLayout)) || strings.Contains(last.Text, "{{") {
		t.Fatalf("renewal message: %+v", last)
	}
	if ev := f.capture(app, f.appCapture("CUST-2", accept(underwriting))).Events[0]; ev.Type != consent.Changed {
		t.Fatalf("accept of active until-withdrawn consent: %s", ev.Type)
	}

	f.now = f.now.AddDate(0, 0, 366)
	a, _ := f.e.Artefact(f.ctx, "CUST-2")
	if a.Purposes[offers].State != consent.StateExpired || a.Purposes[offers].Valid || a.Purposes[offers].Reason != consent.ReasonExpired {
		t.Fatalf("expired by clock: %+v", a.Purposes[offers])
	}
	if ev := f.capture(app, f.appCapture("CUST-2", accept(offers))).Events[0]; ev.Type != consent.Renewed {
		t.Fatalf("accept of expired consent: %s", ev.Type)
	}
	if ev := f.capture(app, f.appCapture("CUST-2", decline(offers))).Events[0]; ev.Type != consent.Withdrawn {
		t.Fatalf("decline of renewed consent: %s", ev.Type)
	}
	declined := f.capture(app, f.appCapture("CUST-2", decline(partners)))
	if declined.Events[0].Type != consent.Declined {
		t.Fatal("decline of never asked")
	}
	_, err := f.e.Capture(f.ctx, teller, engine.Capture{Principal: "CUST-2", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-117"}, Channel: "branch", Method: consent.MethodReadAloud, Notice: f.noticeRef("hi"), Choices: []engine.ChoiceReq{accept(partners)}})
	r := refused(t, err, engine.RefuseReaskTooSoon)
	if r[0].Purpose != partners || !r[0].ReaskAfter.Equal(f.now.AddDate(0, 0, 90)) {
		t.Fatalf("reask refusal: %+v", r[0])
	}
	if ev := f.capture(app, f.appCapture("CUST-2", accept(partners))).Events[0]; ev.Type != consent.Given {
		t.Fatal("the person may change their own mind")
	}
	if ev := f.capture(app, f.appCapture("CUST-2", decline(partners))).Events[0]; ev.Type != consent.Withdrawn {
		t.Fatal("decline of active")
	}
	f.now = f.now.AddDate(0, 0, 91)
	if ev := f.capture(teller, engine.Capture{Principal: "CUST-2", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-117"}, Channel: "branch", Method: consent.MethodReadAloud, Notice: f.noticeRef("hi"), Choices: []engine.ChoiceReq{decline(partners)}}).Events[0]; ev.Type != consent.Declined || ev.RecordedBy.Subject != "OP-117" || ev.System != consent.JobSystem {
		t.Fatalf("operator decline: %+v", ev)
	}
	f.now = f.now.AddDate(0, 0, 91)
	if ev := f.capture(teller, engine.Capture{Principal: "CUST-2", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-117"}, Channel: "branch", Method: consent.MethodReadAloud, Notice: f.noticeRef("hi"), Choices: []engine.ChoiceReq{accept(partners)}}).Events[0]; ev.Type != consent.Given || ev.Notice.Language != "hi" {
		t.Fatalf("operator accept after wait: %+v", ev)
	}
	p, _ := f.st.Principal(f.ctx, "CUST-2")
	if p.Lang != "hi" {
		t.Fatal("principal language follows the last notice")
	}
}

func TestImportAndNoticeSent(t *testing.T) {
	f := newFixture(t)
	orig := t0.AddDate(-2, 0, 0)
	out := f.capture(app, engine.Capture{Principal: "CUST-3", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "web", Method: consent.MethodImport,
		Import: &consent.Import{Source: "legacy-crm", OriginalAt: orig}, Choices: []engine.ChoiceReq{accept(underwriting), accept(offers), decline(partners)}})
	for _, ev := range out.Events {
		if ev.Type != consent.Imported || ev.Import == nil || ev.Notice != nil || ev.PurposeVersion == 0 {
			t.Fatalf("imported event: %+v", ev)
		}
	}
	uw := out.Artefact.Purposes[underwriting]
	if !uw.NoticePending || uw.State != consent.Active || !uw.Since.Equal(orig) || uw.Notice != nil {
		t.Fatalf("imported underwriting: %+v", uw)
	}
	if of := out.Artefact.Purposes[offers]; of.State != consent.StateExpired || !of.Expires.Equal(orig.AddDate(0, 0, 365)) {
		t.Fatalf("imported duration consent from two years ago is expired: %+v", of)
	}
	if pc := out.Artefact.Purposes[partners]; pc.NoticePending || pc.State != consent.StateDeclined {
		t.Fatalf("imported decline: %+v", pc)
	}
	chain, _ := f.st.AllEvents(f.ctx, "CUST-3")
	if chain[1].Template != consent.TemplateConsentGiven || chain[1].Language != "en" {
		t.Fatalf("import message uses English without a notice: %+v", chain[1])
	}

	ref := *f.noticeRef("hi")
	ev, cleared, err := f.e.NoticeSent(f.ctx, teller, engine.NoticeSentReq{Principal: "CUST-3", Notice: ref, Channel: "sms", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-117"}})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != consent.NoticeSent || ev.RecordedBy.Subject != "OP-117" || ev.Notice.Language != "hi" || ev.Channel != "sms" || ev.N != int64(len(chain)+1) {
		t.Fatalf("notice_sent: %+v", ev)
	}
	if len(cleared) != 2 || cleared[0] != offers || cleared[1] != underwriting {
		t.Fatalf("cleared: %v", cleared)
	}
	a, _ := f.e.Artefact(f.ctx, "CUST-3")
	if a.Purposes[underwriting].NoticePending || a.Purposes[offers].NoticePending {
		t.Fatal("notice_pending not cleared")
	}
	if _, cleared, _ := f.e.NoticeSent(f.ctx, teller, engine.NoticeSentReq{Principal: "CUST-3", Notice: ref, Channel: "sms", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-117"}}); len(cleared) != 0 {
		t.Fatal("second notice clears nothing")
	}
	bad := ref
	bad.Hash = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	_, _, err = f.e.NoticeSent(f.ctx, teller, engine.NoticeSentReq{Principal: "CUST-3", Notice: bad, Channel: "sms", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-117"}})
	invalid(t, err, engine.InvalidNoticeHashMismatch)
	_, _, err = f.e.NoticeSent(f.ctx, teller, engine.NoticeSentReq{Principal: "CUST-3", Notice: ref, Channel: "sms", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-999"}})
	invalid(t, err, engine.InvalidRecordedByMismatch)
	p, _ := f.st.Principal(f.ctx, "CUST-3")
	if p.Lang != "hi" {
		t.Fatal("notice_sent sets the principal language")
	}
}

func TestCaptureRefusals(t *testing.T) {
	f := newFixture(t)
	yes := true

	_, err := f.e.Capture(f.ctx, app, engine.Capture{Principal: "KID-1", ChildOrWard: &yes, Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{accept(underwriting)}})
	refused(t, err, engine.RefuseGuardianRequired)
	_, err = f.e.Capture(f.ctx, app, engine.Capture{Principal: "KID-1", Actor: consent.Actor{Type: consent.ActorGuardian, ID: "PARENT-1"}, Channel: "app", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{accept(underwriting)}})
	refused(t, err, engine.RefuseGuardianRequired)

	guardian := engine.Capture{Principal: "KID-1", ChildOrWard: &yes, Actor: consent.Actor{Type: consent.ActorGuardian, ID: "PARENT-1", Verification: &consent.Verification{Method: "digilocker", Reference: "DL-1"}},
		RecordedBy: &consent.RecordedBy{Subject: "OP-117"}, Channel: "branch", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{accept(offers), accept(partners), decline(underwriting)}}
	_, err = f.e.Capture(f.ctx, app, guardian)
	r := refused(t, err, engine.RefuseChildBarred, engine.RefuseChildBarred)
	if r[0].Purpose != offers || r[1].Purpose != partners {
		t.Fatalf("refusals name purposes: %+v", r)
	}
	if p, _ := f.st.Principal(f.ctx, "KID-1"); p != nil {
		t.Fatal("a refused capture writes nothing")
	}
	guardian.Choices = []engine.ChoiceReq{decline(offers), accept(underwriting)}
	_, err = f.e.Capture(f.ctx, app, guardian)
	refused(t, err, engine.RefuseChildBarred)
	guardian.Choices = []engine.ChoiceReq{decline(offers)}
	out := f.capture(app, guardian)
	if ev := out.Events[0]; !*ev.ChildOrWard || ev.Actor.Verification == nil || ev.RecordedBy.Subject != "OP-117" || !out.Artefact.ChildOrWard {
		t.Fatalf("guardian decline: %+v", ev)
	}
	_, err = f.e.Capture(f.ctx, app, f.appCapture("KID-1", decline(offers)))
	refused(t, err, engine.RefuseGuardianRequired)
	no := false
	cleared := f.capture(teller, engine.Capture{Principal: "KID-1", ChildOrWard: &no, Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-117"}, Channel: "branch", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{decline(partners)}})
	if cleared.Artefact.ChildOrWard {
		t.Fatal("an operator clears the flag")
	}

	pre := f.appCapture("CUST-4", engine.ChoiceReq{Purpose: offers, Choice: consent.Accept, Preselected: true}, engine.ChoiceReq{Purpose: underwriting, Choice: consent.Accept, Preselected: true})
	_, err = f.e.Capture(f.ctx, app, pre)
	refused(t, err, engine.RefusePreselectionNotAllowed, engine.RefusePreselectionNotAllowed)

	loose := f.file()
	loose.Policy.PreselectOptional = true
	f.publish(loose, 1)
	_, err = f.e.Capture(f.ctx, app, pre)
	r = refused(t, err, engine.RefusePreselectionNotAllowed)
	if r[0].Purpose != underwriting {
		t.Fatal("mandatory purposes still need an explicit accept")
	}
	pre.Choices = pre.Choices[:1]
	if ev := f.capture(app, pre).Events[0]; !*ev.Preselected {
		t.Fatal("preselected recorded")
	}

	retired := f.file()
	retired.Policy.PreselectOptional = true
	retired.Purposes[3].Retired = true
	retired.Notices[0].Purposes = retired.Notices[0].Purposes[:3]
	retired.Notices[0].Version = 6
	f.publish(retired, 2)
	_, err = f.e.Capture(f.ctx, app, f.appCapture("CUST-4", accept(partners)))
	invalid(t, err, engine.InvalidNoticePurposeMismatch)
	_, err = f.e.Capture(f.ctx, app, engine.Capture{Principal: "CUST-4", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Choices: []engine.ChoiceReq{decline(partners)}})
	refused(t, err, engine.RefusePurposeRetired)
	if a, _ := f.e.Artefact(f.ctx, "CUST-4"); a.Purposes[offers].State != consent.Active {
		t.Fatal("existing records stay")
	}
}

func TestOldNoticeCapture(t *testing.T) {
	f := newFixture(t)
	old := f.noticeRef("en")
	wording := f.file()
	wording.Notices[0].Version = 6
	wording.Notices[0].Links.Rights = "https://acme-lending.example/rights-v2"
	f.publish(wording, 1)
	if f.noticeRef("en").Version != 6 {
		t.Fatal("notice v6 current")
	}
	stale := engine.Capture{Principal: "CUST-5", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Notice: old, Choices: []engine.ChoiceReq{accept(offers)}}
	out := f.capture(app, stale)
	if ev := out.Events[0]; !*ev.StaleNotice || ev.Notice.Version != 5 || ev.PurposeVersion != 3 || !out.Artefact.Purposes[offers].StaleNotice || !out.Artefact.Purposes[offers].Valid {
		t.Fatalf("accept_and_flag: %+v", ev)
	}

	refuse := f.file()
	refuse.Notices[0].Version = 6
	refuse.Notices[0].Links.Rights = "https://acme-lending.example/rights-v2"
	refuse.Policy.OldNoticeCapture = consent.Refuse
	f.publish(refuse, 2)
	_, err := f.e.Capture(f.ctx, app, stale)
	refused(t, err, engine.RefuseNoticeNotCurrent)

	reconsent := f.file()
	reconsent.Notices[0].Version = 7
	reconsent.Purposes[2].DataItems = []consent.ID{"mobile"}
	reconsent.Purposes[2].Version = 4
	reconsent.Purposes[2].NeedsReconsent = true
	f.publish(reconsent, 3)
	_, err = f.e.Capture(f.ctx, app, stale)
	refused(t, err, engine.RefuseNoticeNotCurrent)
	stale.Choices = []engine.ChoiceReq{accept(underwriting)}
	if ev := f.capture(app, stale).Events[0]; !*ev.StaleNotice || ev.PurposeVersion != 1 {
		t.Fatalf("purpose without re-consent version still accepted and flagged: %+v", ev)
	}
	a, _ := f.e.Artefact(f.ctx, "CUST-5")
	of := a.Purposes[offers]
	if of.State != consent.StateSuperseded || !of.Valid || of.GraceEnds == nil || !of.GraceEnds.Equal(t0.AddDate(0, 0, 30)) || !of.Until.Equal(*of.GraceEnds) {
		t.Fatalf("superseded by the re-consent publish: %+v", of)
	}
	if ev := f.capture(app, f.appCapture("CUST-5", accept(offers))).Events[0]; ev.Type != consent.Given || ev.PurposeVersion != 4 {
		t.Fatalf("re-consent on the current notice: %+v", ev)
	}
}

func TestCaptureInvalid(t *testing.T) {
	f := newFixture(t)
	base := func() engine.Capture { return f.appCapture("CUST-6", accept(offers)) }
	cases := []struct {
		name string
		c    engine.Caller
		mut  func(*engine.Capture)
		code string
	}{
		{"principal", app, func(c *engine.Capture) { c.Principal = "bad id" }, engine.InvalidPrincipal},
		{"actor type", app, func(c *engine.Capture) { c.Actor.Type = "robot" }, engine.InvalidActor},
		{"guardian without id", app, func(c *engine.Capture) { c.Actor = consent.Actor{Type: consent.ActorGuardian} }, engine.InvalidActor},
		{"method", app, func(c *engine.Capture) { c.Method = "phone" }, engine.InvalidMethod},
		{"import without method", app, func(c *engine.Capture) { c.Import = &consent.Import{Source: "x", OriginalAt: t0} }, engine.InvalidMethod},
		{"method import without import", app, func(c *engine.Capture) { c.Method = consent.MethodImport }, engine.InvalidMethod},
		{"channel", app, func(c *engine.Capture) { c.Channel = "carrier-pigeon" }, engine.InvalidChannelUnknown},
		{"custom float", app, func(c *engine.Capture) { c.Custom = consent.Custom{"score": 0.5} }, engine.InvalidCustomValueType},
		{"custom big integer", app, func(c *engine.Capture) { c.Custom = consent.Custom{"n": int64(1 << 60)} }, engine.InvalidCustomValueType},
		{"staff recorded_by mismatch", teller, func(c *engine.Capture) { c.RecordedBy = &consent.RecordedBy{Subject: "someone-else"} }, engine.InvalidRecordedByMismatch},
		{"staff operator id mismatch", teller, func(c *engine.Capture) { c.Actor = consent.Actor{Type: consent.ActorOperator, ID: "OP-1"} }, engine.InvalidRecordedByMismatch},
		{"notice language", app, func(c *engine.Capture) { c.Notice.Language = "fr" }, engine.InvalidLanguage},
		{"notice unknown version", app, func(c *engine.Capture) { c.Notice.Version = 9 }, engine.InvalidNoticeUnknown},
		{"notice unknown id", app, func(c *engine.Capture) { c.Notice.ID = "other" }, engine.InvalidNoticeUnknown},
		{"notice language not published", app, func(c *engine.Capture) { c.Notice.Language = "ta" }, engine.InvalidNoticeUnknown},
		{"notice hash", app, func(c *engine.Capture) { c.Notice.Hash = "sha256:00" }, engine.InvalidNoticeHashMismatch},
		{"privacy policy hash", app, func(c *engine.Capture) { c.Notice.PrivacyPolicyHash = "sha256:00" }, engine.InvalidNoticeHashMismatch},
		{"no choices", app, func(c *engine.Capture) { c.Choices = nil }, engine.InvalidChoice},
		{"bad choice", app, func(c *engine.Capture) { c.Choices[0].Choice = "maybe" }, engine.InvalidChoice},
		{"duplicate purpose", app, func(c *engine.Capture) { c.Choices = append(c.Choices, accept(offers)) }, engine.InvalidChoice},
		{"unknown purpose", app, func(c *engine.Capture) { c.Choices[0].Purpose = "ghost" }, engine.InvalidPurposeUnknown},
		{"legitimate use purpose", app, func(c *engine.Capture) { c.Choices[0].Purpose = servicing }, engine.InvalidPurposeNotConsent},
		{"accept without notice", app, func(c *engine.Capture) { c.Notice = nil }, engine.InvalidNoticeRequired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := base()
			c.mut(&req)
			_, err := f.e.Capture(f.ctx, c.c, req)
			invalid(t, err, c.code)
		})
	}
	if p, _ := f.st.Principal(f.ctx, "CUST-6"); p != nil {
		t.Fatal("nothing written")
	}
	if ev := f.capture(teller, engine.Capture{Principal: "CUST-6", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "branch", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{decline(offers)}}).Events[0]; ev.RecordedBy.Subject != "OP-117" {
		t.Fatalf("staff token records its subject: %+v", ev)
	}
	if ev := f.capture(app, engine.Capture{Principal: "CUST-6", Actor: consent.Actor{Type: consent.ActorOperator, ID: "OP-5"}, Channel: "branch", Method: consent.MethodReadAloud, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{decline(offers)}}).Events[0]; ev.RecordedBy.Subject != "OP-5" || ev.System != "mobile-app" {
		t.Fatalf("system key defaults recorded_by to the operator: %+v", ev)
	}
	if _, err := (&engine.Engine{Store: f.st, Config: config.NewHistoryFrom(), Signer: f.e.Signer}).Capture(f.ctx, app, base()); !errors.Is(err, engine.ErrNotReady) {
		t.Fatalf("no config: %v", err)
	}
}

func TestCheck(t *testing.T) {
	f := newFixture(t)
	f.capture(app, f.appCapture("CUST-7", accept(underwriting), accept(offers)))
	f.capture(app, engine.Capture{Principal: "CUST-7", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Choices: []engine.ChoiceReq{decline(underwriting)}})
	yes := true
	f.capture(app, engine.Capture{Principal: "KID-2", ChildOrWard: &yes, Actor: consent.Actor{Type: consent.ActorGuardian, ID: "P"}, Channel: "app", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{decline(offers)}})

	results, err := f.e.Check(f.ctx, smsK, []string{"CUST-7", "NOBODY", "KID-2"}, []consent.ID{offers, servicing})
	if err != nil || len(results) != 6 {
		t.Fatalf("check: %v %d", err, len(results))
	}
	want := []consent.Result{
		{Principal: "CUST-7", Purpose: offers, Valid: true, Basis: consent.ValidByConsent, Until: t0.AddDate(0, 0, 365)},
		{Principal: "CUST-7", Purpose: servicing, Valid: true, Basis: consent.ValidByLegitimateUse},
		{Principal: "NOBODY", Purpose: offers, Reason: consent.ReasonNeverAsked},
		{Principal: "NOBODY", Purpose: servicing, Valid: true, Basis: consent.ValidByLegitimateUse},
		{Principal: "KID-2", Purpose: offers, Reason: consent.ReasonChildBarred},
		{Principal: "KID-2", Purpose: servicing, Valid: true, Basis: consent.ValidByLegitimateUse},
	}
	for i, r := range results {
		if r.Principal != want[i].Principal || r.Purpose != want[i].Purpose || r.Valid != want[i].Valid || r.Basis != want[i].Basis || r.Reason != want[i].Reason || !r.Until.Equal(want[i].Until) {
			t.Fatalf("result %d: %+v, want %+v", i, r, want[i])
		}
	}
	los := engine.Caller{System: "los"}
	r, _ := f.e.Check(f.ctx, los, []string{"CUST-7"}, []consent.ID{offers, underwriting})
	if r[0].Reason != consent.ReasonNotMapped || !r[1].Valid || r[1].Basis != consent.ValidByLaw {
		t.Fatalf("mapping and law: %+v", r)
	}
	logged, _, err := f.st.ChecksOf(f.ctx, "CUST-7", time.Time{}, time.Time{}, "", 100)
	if err != nil || len(logged) != 4 {
		t.Fatalf("logged checks: %d %v", len(logged), err)
	}
	if _, err := f.e.Check(f.ctx, smsK, []string{"CUST-7"}, []consent.ID{"ghost"}); !errors.As(err, new(*engine.ErrBadRequest)) {
		t.Fatal("unknown purpose")
	}
	if _, err := f.e.Check(f.ctx, smsK, []string{"bad id"}, []consent.ID{offers}); err == nil {
		t.Fatal("bad principal")
	}
	if _, err := f.e.Check(f.ctx, admin, []string{"CUST-7"}, []consent.ID{offers}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatal("staff cannot check")
	}
	a, err := f.e.Artefact(f.ctx, "CUST-7")
	if err != nil || a.Purposes[underwriting].Basis != consent.ValidByLaw || a.Purposes[underwriting].State != consent.StateWithdrawn || !a.Purposes[underwriting].Valid {
		t.Fatalf("artefact agrees with check: %+v", a.Purposes[underwriting])
	}
	empty, err := f.e.Artefact(f.ctx, "NOBODY")
	if err != nil || empty.Chain.N != 0 || empty.Chain.Head != nil || len(empty.Purposes) != 1 || empty.Purposes[servicing].Basis != consent.ValidByLegitimateUse {
		t.Fatalf("empty artefact: %+v", empty)
	}
	f.verifyArtefact(empty)
	history, _ := f.e.History(f.ctx, "CUST-7", 0, 2)
	if len(history) != 2 || history[1].N != 2 {
		t.Fatal("history paging")
	}
}

func TestFeedAndAck(t *testing.T) {
	f := newFixture(t)
	f.capture(app, f.appCapture("CUST-8", accept(underwriting), accept(offers)))
	f.now = f.now.Add(time.Minute)
	withdrawn := f.capture(app, engine.Capture{Principal: "CUST-8", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Choices: []engine.ChoiceReq{decline(offers)}})
	if _, err := f.st.Sequence(f.ctx, 1000, f.e.Config.SystemsByPurpose()); err != nil {
		t.Fatal(err)
	}
	page, err := f.e.Feed(f.ctx, smsK, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, it := range page.Items {
		types = append(types, string(it.Event.Type))
		if it.Event.Type == consent.Withdrawn && !it.AckRequired {
			t.Fatal("withdrawal needs an ack")
		}
		if it.Event.Purpose == underwriting || it.Event.Type == consent.Message {
			t.Fatalf("not for sms-campaigns: %+v", it.Event)
		}
	}
	if strings.Join(types, ",") != "config_published,given,withdrawn" || page.Next != page.Head || page.Head != 7 {
		t.Fatalf("feed: %v next %d head %d", types, page.Next, page.Head)
	}
	notif, _ := f.e.Feed(f.ctx, engine.Caller{System: notifier}, 0, 100)
	messages := 0
	for _, it := range notif.Items {
		if it.Event.Type == consent.Message {
			messages++
		}
		if it.AckRequired {
			t.Fatal("messages are not stops")
		}
	}
	if messages != 3 {
		t.Fatalf("notifier sees %d messages", messages)
	}
	small, _ := f.e.Feed(f.ctx, smsK, 0, 2)
	if len(small.Items) != 2 || small.Next != small.Items[1].Seq {
		t.Fatalf("full page cursor: %+v", small)
	}
	acked, rejected, err := f.e.Ack(f.ctx, smsK, []string{withdrawn.Events[0].ID, withdrawn.Events[0].ID, "unknown"})
	if err != nil || acked != 1 || len(rejected) != 1 || rejected[0] != "unknown" {
		t.Fatalf("ack: %d %v %v", acked, rejected, err)
	}
	acked, _, _ = f.e.Ack(f.ctx, smsK, []string{withdrawn.Events[0].ID})
	if acked != 1 {
		t.Fatal("already acknowledged counts as acknowledged")
	}
	status, head, _ := f.st.Systems(f.ctx, []consent.ID{sms}, time.Hour)
	if head != 7 || status[0].Cursor == nil || *status[0].Cursor != small.Next || status[0].Unacked != 0 {
		t.Fatalf("systems: %+v", status)
	}
	if _, err := f.e.Feed(f.ctx, admin, 0, 10); !errors.Is(err, engine.ErrForbidden) {
		t.Fatal("staff cannot read the feed")
	}
}

func TestJobs(t *testing.T) {
	f := newFixture(t)
	given := f.capture(app, f.appCapture("CUST-9", accept(offers), accept(underwriting)))

	f.now = f.now.AddDate(0, 0, 340)
	rows, _ := f.st.ReminderCandidates(f.ctx, f.now.AddDate(0, 0, 30), 10)
	if len(rows) != 1 || rows[0].Purpose != offers {
		t.Fatalf("reminder candidates: %+v", rows)
	}
	if err := f.e.Remind(f.ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	chain, _ := f.st.AllEvents(f.ctx, "CUST-9")
	last := chain[len(chain)-1]
	if last.Type != consent.Message || last.Template != consent.TemplateExpiryReminder || last.System != consent.JobSystem || last.Event != "" || !strings.Contains(last.Text, t0.AddDate(0, 0, 365).Format(engine.ExpiryDateLayout)) {
		t.Fatalf("expiry reminder: %+v", last)
	}
	if rows, _ = f.st.ReminderCandidates(f.ctx, f.now.AddDate(0, 0, 30), 10); len(rows) != 0 {
		t.Fatal("one reminder per row")
	}

	f.now = f.now.AddDate(0, 0, 30)
	if cands, _ := f.st.ExpiredCandidates(f.ctx, f.now, 10); len(cands) != 1 {
		t.Fatalf("expired candidates: %+v", cands)
	}
	stale := given.Events[0]
	row := consent.Consent{Principal: "CUST-9", Purpose: offers, EventID: "not-the-row"}
	if err := f.e.Expire(f.ctx, row); err != nil {
		t.Fatal(err)
	}
	if after, _ := f.st.AllEvents(f.ctx, "CUST-9"); len(after) != len(chain) {
		t.Fatal("overtaken candidate must be skipped")
	}
	row.EventID = stale.ID
	if err := f.e.Expire(f.ctx, row); err != nil {
		t.Fatal(err)
	}
	chain, _ = f.st.AllEvents(f.ctx, "CUST-9")
	if last = chain[len(chain)-1]; last.Type != consent.Expired || last.Purpose != offers || last.PurposeVersion != 3 {
		t.Fatalf("expired event: %+v", last)
	}
	a, _ := f.e.Artefact(f.ctx, "CUST-9")
	if a.Purposes[offers].State != consent.StateExpired {
		t.Fatal("base expired")
	}
	if err := f.e.Expire(f.ctx, row); err != nil {
		t.Fatal(err)
	}
	if again, _ := f.st.AllEvents(f.ctx, "CUST-9"); len(again) != len(chain) {
		t.Fatal("expire is idempotent")
	}

	reconsent := f.file()
	reconsent.Purposes[0].DataItems = []consent.ID{"pan", "bank_statement"}
	reconsent.Purposes[0].Version = 2
	reconsent.Purposes[0].NeedsReconsent = true
	reconsent.Notices[0].Version = 6
	published := f.now
	f.publish(reconsent, 1)
	a, _ = f.e.Artefact(f.ctx, "CUST-9")
	uw := a.Purposes[underwriting]
	if uw.State != consent.StateSuperseded || !uw.Valid || !uw.GraceEnds.Equal(published.AddDate(0, 0, 30)) {
		t.Fatalf("derived supersession before the grace job: %+v", uw)
	}
	if n, _ := f.st.StampGrace(f.ctx, underwriting, 2, published.AddDate(0, 0, 30), 10); n != 1 {
		t.Fatalf("stamped %d", n)
	}
	rows, _ = f.st.ReminderCandidates(f.ctx, f.now, 10)
	if len(rows) != 1 || rows[0].Purpose != underwriting {
		t.Fatalf("reconsent reminder candidates: %+v", rows)
	}
	if err := f.e.Remind(f.ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	chain, _ = f.st.AllEvents(f.ctx, "CUST-9")
	if last = chain[len(chain)-1]; last.Template != consent.TemplateReconsentNeeded || last.Purpose != underwriting {
		t.Fatalf("reconsent reminder: %+v", last)
	}
	f.now = f.now.AddDate(0, 0, 29)
	if cands, _ := f.st.GraceEndedCandidates(f.ctx, f.now, 10); len(cands) != 0 {
		t.Fatal("grace still running")
	}
	f.now = f.now.AddDate(0, 0, 2)
	cands, _ := f.st.GraceEndedCandidates(f.ctx, f.now, 10)
	if len(cands) != 1 {
		t.Fatalf("grace ended candidates: %+v", cands)
	}
	if err := f.e.Supersede(f.ctx, cands[0]); err != nil {
		t.Fatal(err)
	}
	chain, _ = f.st.AllEvents(f.ctx, "CUST-9")
	if last = chain[len(chain)-1]; last.Type != consent.Superseded || last.GraceEnds == nil || !last.GraceEnds.Equal(published.AddDate(0, 0, 30)) || last.PurposeVersion != 1 {
		t.Fatalf("superseded event: %+v", last)
	}
	a, _ = f.e.Artefact(f.ctx, "CUST-9")
	if uw = a.Purposes[underwriting]; uw.State != consent.StateSuperseded || uw.Valid || uw.Reason != consent.ReasonSuperseded {
		t.Fatalf("after grace: %+v", uw)
	}
	if ev := f.capture(app, f.appCapture("CUST-9", accept(underwriting))).Events[0]; ev.Type != consent.Given || ev.PurposeVersion != 2 {
		t.Fatalf("re-consent: %+v", ev)
	}

	if _, err := f.e.Check(f.ctx, smsK, []string{"CUST-9"}, []consent.ID{offers}); err != nil {
		t.Fatal(err)
	}
	day := f.now
	f.now = f.now.AddDate(0, 0, 1)
	if err := f.e.Digest(f.ctx, day); err != nil {
		t.Fatal(err)
	}
	if err := f.e.Digest(f.ctx, day); err != nil {
		t.Fatal(err)
	}
	fid, _ := f.st.AllEvents(f.ctx, consent.FiduciaryChain)
	digests := 0
	for _, ev := range fid {
		if ev.Type == consent.ChecksDigest {
			digests++
			if ev.Count == nil || *ev.Count != 1 || ev.Day != day.UTC().Format("2006-01-02") || !strings.HasPrefix(ev.Partition, "checks_") || ev.Hash == "" || ev.System != consent.JobSystem {
				t.Fatalf("digest: %+v", ev)
			}
		}
	}
	if digests != 1 {
		t.Fatalf("%d digests, want 1", digests)
	}
	if ok, _ := f.st.HasDigest(f.ctx, day); !ok {
		t.Fatal("HasDigest")
	}
}

func TestConcurrentDigestsAppendOnce(t *testing.T) {
	f := newFixture(t)
	day := f.now
	f.now = f.now.AddDate(0, 0, 1)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := f.e.Digest(f.ctx, day); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	fid, _ := f.st.AllEvents(f.ctx, consent.FiduciaryChain)
	digests := 0
	for _, ev := range fid {
		if ev.Type == consent.ChecksDigest {
			digests++
		}
	}
	if digests != 1 {
		t.Fatalf("%d digests, want 1", digests)
	}
}

func TestNoMessageSystem(t *testing.T) {
	f := newFixture(t)
	quiet := f.file()
	quiet.Messages = nil
	f.publish(quiet, 1)
	out := f.capture(app, f.appCapture("CUST-10", accept(offers)))
	chain, _ := f.st.AllEvents(f.ctx, "CUST-10")
	if len(chain) != 1 || out.Artefact.Chain.N != 1 {
		t.Fatalf("no message events without messages.system: %d", len(chain))
	}
	f.now = f.now.AddDate(0, 0, 360)
	rows, _ := f.st.ReminderCandidates(f.ctx, f.now.AddDate(0, 0, 30), 10)
	if err := f.e.Remind(f.ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	if chain, _ = f.st.AllEvents(f.ctx, "CUST-10"); len(chain) != 1 {
		t.Fatal("no reminder without messages.system")
	}
}

func TestDeclineFromSupersededAndExpired(t *testing.T) {
	f := newFixture(t)
	f.capture(app, f.appCapture("CUST-12", accept(underwriting), accept(offers)))

	f.now = f.now.AddDate(0, 0, 366)
	if ev := f.capture(app, f.appCapture("CUST-12", decline(offers))).Events[0]; ev.Type != consent.Declined {
		t.Fatalf("decline of expired: %s", ev.Type)
	}

	reconsent := f.file()
	reconsent.Purposes[0].DataItems = []consent.ID{"pan", "bank_statement"}
	reconsent.Purposes[0].Version = 2
	reconsent.Purposes[0].NeedsReconsent = true
	reconsent.Notices[0].Version = 6
	f.publish(reconsent, 1)
	if a, _ := f.e.Artefact(f.ctx, "CUST-12"); a.Purposes[underwriting].State != consent.StateSuperseded {
		t.Fatalf("not superseded: %+v", a.Purposes[underwriting])
	}
	if ev := f.capture(app, f.appCapture("CUST-12", decline(underwriting))).Events[0]; ev.Type != consent.Declined {
		t.Fatalf("decline of superseded: %s", ev.Type)
	}
}

func TestReaskTooSoonForGuardian(t *testing.T) {
	f := newFixture(t)
	open := f.file()
	open.Purposes[0].ChildBarred = false
	open.Purposes[0].Version = 2
	open.Notices[0].Version = 6
	f.publish(open, 1)
	yes := true
	guardian := func(c engine.ChoiceReq) engine.Capture {
		return engine.Capture{Principal: "KID-3", ChildOrWard: &yes, Actor: consent.Actor{Type: consent.ActorGuardian, ID: "PARENT-3", Verification: &consent.Verification{Method: "digilocker", Reference: "DL-3"}},
			Channel: "branch", Method: consent.MethodScreen, Notice: f.noticeRef("en"), Choices: []engine.ChoiceReq{c}}
	}
	if ev := f.capture(app, guardian(decline(underwriting))).Events[0]; ev.Type != consent.Declined {
		t.Fatalf("guardian decline: %s", ev.Type)
	}
	_, err := f.e.Capture(f.ctx, app, guardian(accept(underwriting)))
	if r := refused(t, err, engine.RefuseReaskTooSoon); r[0].Purpose != underwriting || !r[0].ReaskAfter.Equal(f.now.AddDate(0, 0, 90)) {
		t.Fatalf("reask refusal: %+v", r[0])
	}
}

func TestRenderNotice(t *testing.T) {
	f := newFixture(t)
	v, err := f.e.RenderNotice("onboarding", "hi", 0)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := f.e.Config.Notice("onboarding", 0)
	if v.Hash != n.Texts["hi"].Hash || !v.Current || !slices.Contains(v.Languages, "en") || !slices.Contains(v.Languages, "hi") || len(v.Purposes) != len(n.PurposeOrder) {
		t.Fatalf("view: %+v", v)
	}
	if p := v.Purposes[0]; p.LegalBasis == "" || p.Label == "" || p.Label == string(n.PurposeOrder[0]) {
		t.Fatalf("purpose: %+v", p)
	}
	if pol := f.e.Config.Current().Bundle.File.Policy; v.Policy.PreselectOptional != pol.PreselectOptional || v.Policy.ExplicitAcceptMandatory != pol.ExplicitAcceptMandatory {
		t.Fatalf("policy: %+v", v.Policy)
	}
	if _, err := f.e.RenderNotice("onboarding", "ta", 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unpublished language: %v", err)
	}
}

func TestArtefactLabelFollowsNoticeLanguage(t *testing.T) {
	f := newFixture(t)
	en := f.capture(app, f.appCapture("CUST-13", accept(offers))).Artefact.Purposes[offers].Label
	hi := f.capture(app, engine.Capture{Principal: "CUST-13", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Notice: f.noticeRef("hi"), Choices: []engine.ChoiceReq{accept(offers)}}).Artefact.Purposes[offers].Label
	if en == "" || hi == "" || en == hi {
		t.Fatalf("labels en %q hi %q", en, hi)
	}
}

func TestPrincipalIDPattern(t *testing.T) {
	f := newFixture(t)
	file := f.file()
	file.Policy.PrincipalIDPattern = `[a-f0-9]{8}`
	f.publish(file, 1)
	good := strings.Repeat("ab12", 2)

	if _, err := f.e.Capture(f.ctx, app, f.appCapture("CUST-1", accept(offers))); err == nil {
		t.Error("capture of an id outside the pattern succeeded")
	} else {
		invalid(t, err, engine.InvalidPrincipal)
	}
	if _, err := f.e.Capture(f.ctx, app, f.appCapture(good+"0", accept(offers))); err == nil {
		t.Error("the pattern must match in full")
	}
	f.capture(app, f.appCapture(good, accept(offers)))

	_, err := f.e.Check(f.ctx, app, []string{"CUST-1"}, []consent.ID{offers})
	invalid(t, err, engine.InvalidPrincipal)
	if _, err := f.e.Check(f.ctx, app, []string{good}, []consent.ID{offers}); err != nil {
		t.Errorf("check of a matching id: %v", err)
	}
	_, _, err = f.e.NoticeSent(f.ctx, app, engine.NoticeSentReq{Principal: "CUST-1"})
	invalid(t, err, engine.InvalidPrincipal)
	var inv *engine.ErrInvalid
	if !errors.As(err, &inv) || inv.Errors[0].Field != "/principal" {
		t.Errorf("notice-sent error should point at /principal: %v", err)
	}
}

func TestInvalidReportsEveryField(t *testing.T) {
	f := newFixture(t)
	req := f.appCapture("bad id", accept(offers), accept("ghost"), decline(offers))
	req.Channel = "carrier-pigeon"
	req.Method = "phone"
	_, err := f.e.Capture(f.ctx, app, req)
	var inv *engine.ErrInvalid
	if !errors.As(err, &inv) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	got := map[string]string{}
	for _, e := range inv.Errors {
		got[e.Field] = e.Code
	}
	want := map[string]string{
		"/principal": engine.InvalidPrincipal, "/method": engine.InvalidMethod, "/channel": engine.InvalidChannelUnknown,
		"/choices/1/purpose": engine.InvalidPurposeUnknown, "/choices/2/purpose": engine.InvalidChoice,
	}
	if len(got) != len(want) {
		t.Fatalf("fields = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if inv.Errors[0].Code != engine.InvalidPrincipal {
		t.Errorf("first problem = %s, want the principal", inv.Errors[0].Code)
	}

	_, err = f.e.Check(f.ctx, app, []string{"ok", "bad id", "also bad!"}, []consent.ID{offers})
	if !errors.As(err, &inv) || len(inv.Errors) != 2 || inv.Errors[1].Field != "/principals/2" {
		t.Errorf("check: %v", err)
	}
}
