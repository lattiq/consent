package main

// End to end: the command entry points against an embedded Postgres 16. migrate, keys,
// serve with the lending example, capture, check, withdraw, feed, ack, evidence export and
// offline verification, config publish, revocation and shutdown.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lattiq/consent/backend/internal/auth/authtest"
	"github.com/lattiq/consent/backend/internal/sign"
)

var serverURL string // ".../postgres"

func TestMain(m *testing.M) {
	os.Exit(func() int {
		runtime, err := os.MkdirTemp("", "clm-cmd-pg-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(runtime)
		home, _ := os.UserHomeDir()
		port := freePort()
		pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
			Version(embeddedpostgres.V16).Port(uint32(port)).
			BinariesPath(filepath.Join(home, ".embedded-postgres-go", "extracted")).
			RuntimePath(filepath.Join(runtime, "run")).DataPath(filepath.Join(runtime, "data")).
			Logger(io.Discard))
		if err := pg.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "embedded postgres:", err)
			return 1
		}
		defer pg.Stop()
		serverURL = fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres", port)
		return m.Run()
	}())
}

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// blankDB creates an empty database and returns its URL.
func blankDB(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("e2e_%d", time.Now().UnixNano())
	admin, err := pgxpool.New(context.Background(), serverURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(context.Background(), `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	return serverURL[:len(serverURL)-len("postgres")] + name
}

// cli runs one command and returns its stdout.
func cli(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := run(context.Background(), args, &out, &errOut)
	if err != nil {
		err = fmt.Errorf("%w\n%s", err, errOut.String())
	}
	return out.String(), err
}

func mustCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := cli(t, args...)
	if err != nil {
		t.Fatalf("consent %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

type client struct {
	t    *testing.T
	base string
}

func (c client) do(method, path, token string, body any) (int, []byte) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func TestEndToEnd(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CONSENT_DB_URL", blankDB(t))

	if out := mustCLI(t, "migrate"); !strings.Contains(out, "applied") {
		t.Fatalf("migrate: %q", out)
	}
	keyFile := filepath.Join(dir, "signing.key")
	pemKey := mustCLI(t, "keys", "create", "signing")
	if !strings.HasPrefix(pemKey, "-----BEGIN PRIVATE KEY-----") {
		t.Fatalf("signing key output: %.40q", pemKey)
	}
	if err := os.WriteFile(keyFile, []byte(pemKey), 0o600); err != nil {
		t.Fatal(err)
	}
	appKey := strings.TrimSpace(mustCLI(t, "keys", "create", "api", "--system", "mobile-app", "--scopes", "capture,read"))
	smsKey := strings.TrimSpace(mustCLI(t, "keys", "create", "api", "--system", "sms-campaigns", "--scopes", "check,feed"))
	if _, err := cli(t, "keys", "create", "api", "--system", "x", "--scopes", "root"); err == nil {
		t.Error("an unknown scope was accepted")
	}

	idp := authtest.New(t, "consent")
	owner := idp.Token(t, "olivia", map[string]any{"groups": []string{"compliance_owner"}})

	apiAddr, adminAddr := fmt.Sprintf("127.0.0.1:%d", freePort()), fmt.Sprintf("127.0.0.1:%d", freePort())
	ctx, stop := context.WithCancel(context.Background())
	var served sync.WaitGroup
	var serveErr error
	var serveLogs syncBuffer
	served.Go(func() {
		serveErr = run(ctx, []string{"serve", "--addr", apiAddr, "--metrics-addr", adminAddr, "--signing-key-file", keyFile,
			"--oidc-issuer", idp.URL, "--oidc-audience", "consent", "--roles-claim", "groups", "--config", "../../examples/lending/config.yaml"},
			&serveLogs, io.Discard)
	})
	stopped := false
	shutdown := func() {
		if !stopped {
			stopped = true
			stop()
			served.Wait()
		}
	}
	defer shutdown()
	api := client{t, "http://" + apiAddr}
	waitUntil(t, "readyz", func() bool { s, _ := tryGet(api.base + "/readyz"); return s == 200 })

	mustCLI(t, "healthcheck", "--addr", apiAddr)
	if _, err := cli(t, "healthcheck", "--addr", fmt.Sprintf("127.0.0.1:%d", freePort())); err == nil {
		t.Error("healthcheck succeeded against nothing")
	}

	// The bootstrap config is version 1.
	var cur struct {
		Version int `json:"version"`
	}
	status, body := api.do("GET", "/v1/config/versions/current", appKey, nil)
	if err := json.Unmarshal(body, &cur); err != nil {
		t.Fatal(err)
	}
	if status != 200 || cur.Version != 1 {
		t.Fatalf("bootstrap: %d %s", status, body)
	}

	// Capture, check, withdraw.
	status, body = api.do("GET", "/v1/notices/onboarding?lang=en", appKey, nil)
	var notice struct {
		Version int    `json:"version"`
		Hash    string `json:"hash"`
	}
	if err := json.Unmarshal(body, &notice); err != nil {
		t.Fatal(err)
	}
	if status != 200 {
		t.Fatalf("notice: %d %s", status, body)
	}
	choose := func(choice string) {
		status, body := api.do("POST", "/v1/captures", appKey, map[string]any{
			"principal": "CUST-42", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
			"notice":  map[string]any{"id": "onboarding", "version": notice.Version, "language": "en", "hash": notice.Hash},
			"choices": []map[string]any{{"purpose": "loan-offers-sms", "choice": choice}},
		})
		if status != 201 {
			t.Fatalf("capture %s: %d %s", choice, status, body)
		}
	}
	valid := func() (bool, string) {
		status, body := api.do("POST", "/v1/checks", smsKey, map[string]any{"principals": []string{"CUST-42"}, "purposes": []string{"loan-offers-sms"}})
		var r struct {
			Results []struct {
				Valid  bool   `json:"valid"`
				Reason string `json:"reason"`
			} `json:"results"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatal(err)
		}
		if status != 200 || len(r.Results) != 1 {
			t.Fatalf("check: %d %s", status, body)
		}
		return r.Results[0].Valid, r.Results[0].Reason
	}
	if ok, _ := valid(); ok {
		t.Fatal("valid before any capture")
	}
	choose("accept")
	if ok, _ := valid(); !ok {
		t.Fatal("not valid after accept")
	}
	choose("decline")
	if ok, reason := valid(); ok || reason != "withdrawn" {
		t.Fatalf("after withdraw: %v %s", ok, reason)
	}

	// The leader sequences the feed; the withdrawal is a stop the system must acknowledge.
	var stopID string
	waitUntil(t, "stop on the feed", func() bool {
		status, body := api.do("GET", "/v1/feed", smsKey, nil)
		var feed struct {
			Items []struct {
				AckRequired bool `json:"ack_required"`
				Event       struct {
					ID string `json:"id"`
				} `json:"event"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &feed); err != nil {
			t.Fatal(err)
		}
		for _, it := range feed.Items {
			if it.AckRequired {
				stopID = it.Event.ID
			}
		}
		return status == 200 && stopID != ""
	})
	status, body = api.do("POST", "/v1/feed/acks", smsKey, map[string]any{"events": []string{stopID}})
	if status != 200 || !strings.Contains(string(body), `"acknowledged":1`) {
		t.Fatalf("ack: %d %s", status, body)
	}

	// Evidence: export with the CLI, verify offline against the published keys.
	export := filepath.Join(dir, "evidence.json")
	mustCLI(t, "evidence", "export", "CUST-42", "--server", api.base, "--token", owner, "--checks", "-o", export)
	_, jwks := api.do("GET", "/v1/jwks", "", nil)
	jwksFile := filepath.Join(dir, "jwks.json")
	if err := os.WriteFile(jwksFile, jwks, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := mustCLI(t, "evidence", "verify", export, "--jwks", jwksFile); !strings.Contains(out, "verified") {
		t.Errorf("verify: %q", out)
	}
	doc, _ := os.ReadFile(export)
	tampered := filepath.Join(dir, "tampered.json")
	if err := os.WriteFile(tampered, bytes.Replace(doc, []byte(`"accept"`), []byte(`"decline"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := cli(t, "evidence", "verify", tampered, "--jwks", jwksFile); err == nil || !strings.Contains(out, "FAIL") {
		t.Errorf("tampered export verified: %q %v", out, err)
	}
	if _, err := cli(t, "evidence", "export", "CUST-42", "--server", api.base, "--token", idp.Token(t, "nobody", nil)); err == nil {
		t.Error("export without a role succeeded")
	}

	// Config tooling.
	if out := mustCLI(t, "config", "validate", "../../examples/lending/config.yaml"); !strings.Contains(out, "valid") {
		t.Errorf("validate: %q", out)
	}
	// The server serves this file, so publishing it again changes nothing.
	if out := mustCLI(t, "config", "publish", "../../examples/lending/config.yaml", "--server", api.base, "--token", owner); !strings.Contains(out, "unchanged: version 1") {
		t.Errorf("publish: %q", out)
	}
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("fiduciary: {id: x}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cli(t, "config", "validate", bad); err == nil {
		t.Error("an invalid config validated")
	}

	// Keys: a revoked key stops working on an instance that has not cached it.
	revoked := strings.TrimSpace(mustCLI(t, "keys", "create", "api", "--system", "mobile-app", "--scopes", "read"))
	mustCLI(t, "keys", "revoke", strings.Split(revoked, "_")[1])
	if status, _ := api.do("GET", "/v1/principals/CUST-42", revoked, nil); status != 401 {
		t.Errorf("revoked key: %d", status)
	}
	if _, err := cli(t, "checks", "verify", "2020-01-01"); err == nil || !strings.Contains(err.Error(), "no checks_digest") {
		t.Errorf("checks verify without a digest: %v", err)
	}

	// Observability: metrics only on the admin listener, and this instance leads.
	waitUntil(t, "leader metric", func() bool {
		_, m := tryGet("http://" + adminAddr + "/metrics")
		return strings.Contains(m, "consent_leader 1") && strings.Contains(m, `consent_job_duration_seconds_count{consent_job_name="sequence"}`) &&
			strings.Contains(m, `db_client_connection_count{db_client_connection_pool_name="primary"`) && strings.Contains(m, `db_client_operation_duration_seconds_count`)
	})
	if s, _ := tryGet(api.base + "/metrics"); s != 404 {
		t.Errorf("metrics on the API listener: %d", s)
	}

	shutdown()
	if serveErr != nil {
		t.Errorf("serve returned %v after shutdown", serveErr)
	}
	if got, want := phasesLogged(t, serveLogs.String()), []string{"readiness", "delay", "http", "jobs", "database", "telemetry"}; !slices.Equal(got, want) {
		t.Errorf("shutdown phases = %v, want %v", got, want)
	}
}

func TestServeRefusesToStart(t *testing.T) {
	t.Setenv("CONSENT_DB_URL", blankDB(t))
	mustCLI(t, "migrate")
	signer, _, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	pemKey, _ := sign.Encode(signer)
	keyFile := filepath.Join(t.TempDir(), "k.pem")
	if err := os.WriteFile(keyFile, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}

	err = run(context.Background(), []string{"serve", "--addr", "127.0.0.1:0", "--metrics-addr", "127.0.0.1:0", "--signing-key-file", keyFile}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Errorf("unregistered key: %v", err)
	}
	err = run(context.Background(), []string{"serve"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no signing key") {
		t.Errorf("no key: %v", err)
	}
	t.Setenv("CONSENT_DB_URL", "")
	if err = run(context.Background(), []string{"serve"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "CONSENT_DB_URL") {
		t.Errorf("no database: %v", err)
	}
}

func TestHelpIsReadable(t *testing.T) {
	out := mustCLI(t, "--help")
	for _, want := range []string{"serve", "migrate", "healthcheck", "config validate", "config publish", "evidence export", "evidence verify", "checks verify", "keys create signing", "keys revoke", "keys retire", "CONSENT_DB_URL"} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %q", want)
		}
	}
	if _, err := cli(t); err == nil {
		t.Error("no command succeeded")
	}
	if _, err := cli(t, "bogus"); err == nil {
		t.Error("unknown command succeeded")
	}
	if got, want := strings.TrimSpace(mustCLI(t, "version")), version+" ("+commit+")"; got != want {
		t.Errorf("version %q, want %q", got, want)
	}
}

func tryGet(url string) (int, string) {
	resp, err := http.Get(url)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
