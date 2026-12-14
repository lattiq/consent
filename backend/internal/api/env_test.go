package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/auth/authtest"
	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
)

// env is a running server on a store, with the lending example published, one key per
// system and scope set, and staff tokens for every role.
type env struct {
	t      *testing.T
	srv    *httptest.Server
	admin  *httptest.Server
	st     store.Store
	eng    *engine.Engine
	idp    *authtest.IdP
	keys   map[string]string // API keys by system and scopes
	staff  map[string]string // role -> token
	signer *sign.Local
	server *Server
}

const (
	lendingConfig = "../../examples/lending/config.yaml"
	contentDir    = "../../content"
)

// newEnv wires a server on st. st must be empty and migrated.
func newEnv(t *testing.T, st store.Store) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	signer, jwk, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddSigningKey(ctx, store.SigningKey{KID: signer.KID(), PublicKey: signer.Public(), CreatedAt: jwk.CreatedAt.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	history, err := config.NewHistory(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	content, err := config.LoadContent(contentDir)
	if err != nil {
		t.Fatal(err)
	}
	eng := &engine.Engine{Store: st, Config: history, Signer: signer, Labels: content.Labels}
	file, err := config.Load(lendingConfig)
	if err != nil {
		t.Fatal(err)
	}
	bundle, findings, err := config.Render(file, "../../examples/lending", content)
	if err != nil || len(findings) > 0 {
		t.Fatalf("render lending: %v %v", err, findings)
	}
	if _, findings, err := eng.Publish(ctx, engine.Caller{Subject: "test"}, 0, *bundle); err != nil || len(findings) > 0 {
		t.Fatalf("publish lending: %v %v", err, findings)
	}

	idp := authtest.New(t, "consent")
	metrics := newTestMetrics(t, history, st)
	s := &Server{
		Engine:  eng,
		Store:   st,
		Auth:    &auth.Authenticator{Keys: st, OIDC: &auth.OIDC{Issuer: idp.URL, Audience: "consent", RolesClaim: "roles"}},
		Metrics: metrics,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Version: "test",
	}
	e := &env{t: t, server: s, st: st, eng: eng, idp: idp, signer: signer, keys: map[string]string{}, staff: map[string]string{}}
	e.srv = httptest.NewServer(s.Handler())
	e.admin = httptest.NewServer(s.AdminHandler())
	t.Cleanup(e.srv.Close)
	t.Cleanup(e.admin.Close)
	for _, role := range auth.Roles {
		e.staff[role] = idp.Token(t, "staff-"+role, map[string]any{"roles": []string{role}})
	}
	return e
}

// key creates an API key for system with scopes and returns its bearer token.
func (e *env) key(system string, scopes ...string) string {
	e.t.Helper()
	name := system + "/" + strings.Join(scopes, ",")
	if token, ok := e.keys[name]; ok {
		return token
	}
	token, row, err := auth.NewAPIKey(system, scopes)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.CreateAPIKey(context.Background(), row); err != nil {
		e.t.Fatal(err)
	}
	e.keys[name] = token
	return token
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

// json decodes the body into v.
func (r reply) json(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		t.Fatalf("status %d body %s: %v", r.status, r.body, err)
	}
}

// problem decodes the body as a problem and checks its content type.
func (r reply) problem(t *testing.T) Problem {
	t.Helper()
	if ct := r.header.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("status %d content type %q, body %s", r.status, ct, r.body)
	}
	var p Problem
	r.json(t, &p)
	if p.Status != r.status {
		t.Fatalf("problem status %d in a %d response", p.Status, r.status)
	}
	return p
}

// call sends one request to the API listener. body may be nil, a string, []byte or any JSON value.
func (e *env) call(method, path, token string, body any, headers ...string) reply {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = bytes.NewReader([]byte(b))
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header, out}
}

// noticeRef fetches the current onboarding notice in lang and returns the reference a capture submits.
func (e *env) noticeRef(lang string) map[string]any {
	e.t.Helper()
	r := e.call("GET", "/v1/notices/onboarding?lang="+lang, e.key("mobile-app", auth.ScopeRead), nil)
	if r.status != 200 {
		e.t.Fatalf("notice: %d %s", r.status, r.body)
	}
	var n struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
		Hash    string `json:"hash"`
	}
	r.json(e.t, &n)
	return map[string]any{"id": n.ID, "version": n.Version, "language": lang, "hash": n.Hash}
}

// capture posts a principal's choices for purpose from the app, with a fresh notice reference.
func (e *env) capture(principal, purpose, choice string, headers ...string) reply {
	e.t.Helper()
	return e.call("POST", "/v1/captures", e.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": principal, "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice":  e.noticeRef("en"),
		"choices": []map[string]any{{"purpose": purpose, "choice": choice}},
	}, headers...)
}
