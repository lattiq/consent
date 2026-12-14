package evidence_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store/memstore"
)

func TestExportSignVerifyRoundTrip(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	signer, jwk, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	jwk.CreatedAt = now.Add(-time.Hour)
	keys := &sign.Set{Keys: []sign.JWK{jwk}}
	content, err := config.LoadContent("../../content")
	if err != nil {
		t.Fatal(err)
	}
	st := memstore.New()
	st.Now = func() time.Time { return now }
	e := &engine.Engine{Store: st, Config: config.NewHistoryFrom(), Signer: signer, Now: func() time.Time { return now }, Labels: content.Labels}

	dir := "../../examples/lending"
	file, err := config.Load(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b, findings, err := config.Render(file, dir, content)
	if err != nil || len(findings) > 0 {
		t.Fatalf("render: %v %+v", err, findings)
	}
	admin := engine.Caller{Subject: "admin@acme", Roles: []string{"administrator"}}
	if _, findings, err := e.Publish(ctx, admin, 0, *b); err != nil || len(findings) > 0 {
		t.Fatalf("publish: %v %+v", err, findings)
	}

	n, _ := e.Config.Notice("onboarding", 0)
	ref := &consent.NoticeRef{ID: n.ID, Version: n.Version, Language: "en", Hash: n.Texts["en"].Hash}
	app := engine.Caller{System: "mobile-app", Scopes: []string{"capture"}}
	capture := func(c consent.Choice) {
		t.Helper()
		_, err := e.Capture(ctx, app, engine.Capture{Principal: "CUST-1", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Notice: ref,
			Choices: []engine.ChoiceReq{{Purpose: "loan-offers-sms", Choice: c}}})
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	capture(consent.Accept)
	capture(consent.Decline)

	build := func() *evidence.Document {
		t.Helper()
		a, err := e.Artefact(ctx, "CUST-1")
		if err != nil {
			t.Fatal(err)
		}
		events, err := st.AllEvents(ctx, "CUST-1")
		if err != nil {
			t.Fatal(err)
		}
		d, err := evidence.Export(a, events, e.Config.Versions(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := evidence.Sign(d, signer); err != nil {
			t.Fatal(err)
		}
		return d
	}

	d := build()
	if len(d.Events) < 2 {
		t.Fatalf("chain too short: %d", len(d.Events))
	}
	if r := evidence.Verify(d, keys); !r.OK {
		t.Fatalf("clean export fails: %+v", r.Failures)
	}

	tampered := build()
	tampered.Events[0].Channel = "branch"
	if r := evidence.Verify(tampered, keys); r.OK {
		t.Fatal("altered event doc verifies")
	}

	headless := build()
	zero := consent.Hash("sha256:0000000000000000000000000000000000000000000000000000000000000000")
	headless.Chain.Head = &zero
	if r := evidence.Verify(headless, keys); r.OK {
		t.Fatal("altered head verifies")
	}

	forged := build()
	forged.Artefact.ConfigVersion++
	if err := evidence.Sign(forged, signer); err != nil {
		t.Fatal(err)
	}
	if r := evidence.Verify(forged, keys); !failed(r, evidence.CheckArtefactSig) {
		t.Fatalf("artefact changed under a valid export signature: %+v", r.Failures)
	}

	noNotice := build()
	last := noNotice.Events[len(noNotice.Events)-1]
	noNotice.Events = append(noNotice.Events, consent.Event{ID: "x", Type: consent.NoticeSent, Principal: last.Principal, N: last.N + 1, At: last.At, ConfigVersion: last.ConfigVersion})
	if r := evidence.Verify(noNotice, keys); r.OK {
		t.Fatal("notice_sent without a notice verifies")
	}
}

func failed(r evidence.Report, c evidence.Check) bool {
	for _, f := range r.Failures {
		if f.Check == c {
			return true
		}
	}
	return false
}
