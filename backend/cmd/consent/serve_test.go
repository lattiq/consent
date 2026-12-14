package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
)

func TestServeRefusesIssuerWithoutAudience(t *testing.T) {
	err := run(context.Background(), []string{"serve", "--db-url", "postgres://unused", "--oidc-issuer", "https://idp.example"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "audience") {
		t.Fatalf("serve accepted an issuer without an audience: %v", err)
	}
}

func TestHTTPServerLimits(t *testing.T) {
	s := newHTTPServer(":0", nil, httpTimeouts{read: defaultReadTimeout, write: defaultWriteTimeout, idle: defaultIdleTimeout})
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.WriteTimeout <= 0 || s.IdleTimeout <= 0 {
		t.Errorf("a timeout is unset: %+v", s)
	}
	if s.MaxHeaderBytes <= 0 || s.MaxHeaderBytes > 64<<10 {
		t.Errorf("MaxHeaderBytes = %d", s.MaxHeaderBytes)
	}
}

func TestParseServeDefaultsAndEnvironment(t *testing.T) {
	t.Setenv("CONSENT_DB_URL", "postgres://u:pw@db/x")
	t.Setenv("CONSENT_DB_MAX_CONNS", "12")
	t.Setenv("CONSENT_LOG_LEVEL", "debug")
	t.Setenv("CONSENT_READ_TIMEOUT", "45s")
	t.Setenv("CONSENT_RATE_LIMIT_IP", "5")
	o, err := parseServe([]string{"--db-conn-max-lifetime", "10m"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.dbMaxConns != 12 || o.dbConnMaxLifetime != 10*time.Minute || o.logLevel != "debug" || o.timeouts.read != 45*time.Second {
		t.Errorf("options = %+v", o)
	}
	if o.timeouts.write != defaultWriteTimeout || o.timeouts.idle != defaultIdleTimeout || o.logFormat != "json" {
		t.Errorf("defaults = %+v", o)
	}
	if l := o.rateLimits.IP; l.Rate != 5 || l.Burst != 10 {
		t.Errorf("ip limit = %+v, want rate 5 burst 10", l)
	}
	if o.rateLimits.Caller.Rate != 0 {
		t.Errorf("caller limit is on by default: %+v", o.rateLimits.Caller)
	}
}

func TestParseServeRejectsBadSettings(t *testing.T) {
	t.Setenv("CONSENT_DB_URL", "postgres://unused")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"read timeout below floor":  {[]string{"--read-timeout", "100ms"}, "--read-timeout"},
		"idle timeout below floor":  {[]string{"--idle-timeout", "0s"}, "--idle-timeout"},
		"write below the deadline":  {[]string{"--write-timeout", "5s"}, "--write-timeout"},
		"log level":                 {[]string{"--log-level", "loud"}, "--log-level"},
		"log format":                {[]string{"--log-format", "xml"}, "--log-format"},
		"sample ratio":              {[]string{"--trace-sample-ratio", "2"}, "--trace-sample-ratio"},
		"negative pool":             {[]string{"--db-max-conns", "-1"}, "--db-max-conns"},
		"negative rate":             {[]string{"--rate-limit-ip", "-1"}, "--rate-limit-ip"},
		"key uri and file":          {[]string{"--signing-key-uri", "env://K", "--signing-key-file", "/k"}, "not both"},
		"malformed environment int": {nil, "CONSENT_DB_MAX_CONNS"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "malformed environment int" {
				t.Setenv("CONSENT_DB_MAX_CONNS", "many")
			}
			if _, err := parseServe(tc.args, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestPrintConfigRedactsSecrets(t *testing.T) {
	t.Setenv("CONSENT_DB_URL", "postgres://app:hunter2@db:5432/consent")
	var out bytes.Buffer
	err := run(context.Background(), []string{"serve", "--print-config", "--replica-url", "postgres://ro:swordfish@replica/consent", "--environment", "staging"}, &out, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Contains(s, "hunter2") || strings.Contains(s, "swordfish") {
		t.Fatalf("password printed:\n%s", s)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["db-url"] != "postgres://app:xxxxx@db:5432/consent" || got["environment"] != "staging" || got["addr"] != ":8080" || got["log-level"] != "info" {
		t.Errorf("resolved = %v", got)
	}
}

func TestRedactHidesEveryPasswordForm(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://app:hunter2@db/consent":                          "postgres://app:xxxxx@db/consent",
		"postgres://app@db/consent?password=hunter2&sslmode=require": "postgres://app@db/consent?password=xxxxx&sslmode=require",
		"host=db user=app password=hunter2 dbname=consent":           "host=db user=app password=xxxxx dbname=consent",
		"host=db password = 'hun ter\\'2' dbname=consent":            "host=db password = xxxxx dbname=consent",
		"host=db sslpassword=s3 user=app":                            "host=db sslpassword=xxxxx user=app",
	} {
		if got := redact("db-url", in); got != want || strings.Contains(got, "hunter2") {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
	if got := redact("addr", ":8080"); got != ":8080" {
		t.Errorf("other flag changed: %q", got)
	}
}

func TestWarnUnknownEnv(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	f := newFlags("serve", "", "", io.Discard)
	f.str("addr", "", "")
	warnUnknownEnv(context.Background(), log, []string{"CONSENT_ADDR=:1", "CONSENT_SIGNING_KEY=secret", "CONSENT_SYSTEM=s", "CONSENT_SCOPES=read", "CONSENT_TOKEN=t", "CONSENT_APP_ROLE=r", "CONSENT_ADDER=hidden-value", "PATH=/bin"}, knownEnv(f))
	s := logs.String()
	if !strings.Contains(s, "CONSENT_ADDER") || strings.Contains(s, "CONSENT_ADDR\"") || strings.Contains(s, "PATH") || strings.Contains(s, "hidden-value") {
		t.Errorf("log = %s", s)
	}
	if strings.Count(s, "\n") != 1 {
		t.Errorf("want one warning, got:\n%s", s)
	}
}

func TestSuperviseRestartsAfterPanic(t *testing.T) {
	var logs bytes.Buffer
	a := &app{log: slog.New(slog.NewJSONHandler(&logs, nil))}
	if !a.recovering(context.Background(), "boom", func() { panic("kaboom") }) {
		t.Fatal("panic not reported")
	}
	if a.recovering(context.Background(), "fine", func() {}) {
		t.Fatal("clean return reported as a panic")
	}
	for _, want := range []string{`"level":"ERROR"`, `"task":"boom"`, `"panic":"kaboom"`, "goroutine"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %s: %s", want, logs.String())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runs := 0
	a.supervise(ctx, "boom", func() { runs++; panic("again") }) // must return once ctx is done
	if runs != 1 {
		t.Errorf("runs = %d", runs)
	}
}

func TestTeardownSharesOneBudget(t *testing.T) {
	st := &slowCloseStore{release: make(chan struct{})}
	a := &app{st: st, log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	flushed := false
	start := time.Now()
	const budget = 100 * time.Millisecond
	a.teardown(budget, func(ctx context.Context) error {
		flushed = true
		<-ctx.Done() // a flush that uses the whole budget
		return ctx.Err()
	})
	took := time.Since(start)
	defer close(st.release)
	for i := 0; i < 100 && !st.closing.Load(); i++ { // Close runs in its own goroutine
		time.Sleep(10 * time.Millisecond)
	}
	if !flushed || !st.closing.Load() {
		t.Errorf("flushed=%v closing=%v", flushed, st.closing.Load())
	}
	if took > budget+budget/2 {
		t.Errorf("teardown took %v with a blocked flush and Close, want about %v in all", took, budget)
	}
}

// slowCloseStore blocks Close until release is closed.
type slowCloseStore struct {
	store.Store
	release chan struct{}
	closing atomic.Bool
}

func (s *slowCloseStore) Close() {
	s.closing.Store(true)
	<-s.release
}

func TestLoadSignerFromURI(t *testing.T) {
	signer, _, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	pemKey, _ := sign.Encode(signer)
	file := filepath.Join(t.TempDir(), "k.pem")
	if err := os.WriteFile(file, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SIGNING_PEM", string(pemKey))
	t.Setenv("CONSENT_SIGNING_KEY", "")
	for _, uri := range []string{"file://" + file, "env://TEST_SIGNING_PEM"} {
		got, err := loadSigner(uri)
		if err != nil || got.KID() != signer.KID() {
			t.Errorf("%s: %v", uri, err)
		}
	}
	for _, uri := range []string{"", "vault://x", "file://", "/plain/path"} {
		if _, err := loadSigner(uri); err == nil {
			t.Errorf("%q accepted", uri)
		}
	}
}
