// Command gen writes the evidence fixture the SDK tests verify: evidence.json
// (a signed export with three consent events) and jwks.json (the signing key).
// Run from backend/: go run ./tools/fixturegen [output-dir]. The output directory
// defaults to ../sdk/testdata. The signing key is new on every run, so the files differ each time.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store/memstore"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx := context.Background()
	now := time.Date(2026, 10, 8, 10, 0, 0, 0, time.FixedZone("IST", 19800))
	signer, jwk, err := sign.Generate()
	if err != nil {
		return err
	}
	jwk.CreatedAt = now.Add(-time.Hour).UTC()
	content, err := config.LoadContent("content")
	if err != nil {
		return err
	}
	st := memstore.New()
	st.Now = func() time.Time { return now }
	e := &engine.Engine{Store: st, Config: config.NewHistoryFrom(), Signer: signer, Now: func() time.Time { return now }, Labels: content.Labels}

	dir := "examples/lending"
	file, err := config.Load(filepath.Join(dir, "config.yaml"))
	if err != nil {
		return err
	}
	b, findings, err := config.Render(file, dir, content)
	if err != nil || len(findings) > 0 {
		return fmt.Errorf("render: %v %+v", err, findings)
	}
	admin := engine.Caller{Subject: "admin@acme", Roles: []string{"administrator"}}
	if _, findings, err := e.Publish(ctx, admin, 0, *b); err != nil || len(findings) > 0 {
		return fmt.Errorf("publish: %v %+v", err, findings)
	}

	n, _ := e.Config.Notice("onboarding", 0)
	ref := &consent.NoticeRef{ID: n.ID, Version: n.Version, Language: "en", Hash: n.Texts["en"].Hash}
	app := engine.Caller{System: "mobile-app", Scopes: []string{"capture"}}
	for _, c := range []consent.Choice{consent.Accept, consent.Decline, consent.Accept} {
		_, err := e.Capture(ctx, app, engine.Capture{
			Principal: "CUST-0042871", Actor: consent.Actor{Type: consent.ActorPrincipal}, Channel: "app", Method: consent.MethodScreen, Notice: ref,
			Choices: []engine.ChoiceReq{{Purpose: "loan-offers-sms", Choice: c}},
		})
		if err != nil {
			return err
		}
		now = now.Add(time.Minute)
	}

	a, err := e.Artefact(ctx, "CUST-0042871")
	if err != nil {
		return err
	}
	events, err := st.AllEvents(ctx, "CUST-0042871")
	if err != nil {
		return err
	}
	d, err := evidence.Export(a, events, e.Config.Versions(), nil)
	if err != nil {
		return err
	}
	if err := evidence.Sign(d, signer); err != nil {
		return err
	}
	keys := &sign.Set{Keys: []sign.JWK{jwk}}
	if r := evidence.Verify(d, keys); !r.OK {
		return fmt.Errorf("fixture does not verify: %+v", r.Failures)
	}
	out := "../sdk/testdata"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := write(filepath.Join(out, "evidence.json"), d); err != nil {
		return err
	}
	return write(filepath.Join(out, "jwks.json"), keys)
}

func write(path string, v any) error {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}
