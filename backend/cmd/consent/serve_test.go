package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/api"
	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/postgres"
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
	if o.shutdownDelay != 0 || o.dbConnectTimeout != 30*time.Second || o.traceSampleRatioSet {
		t.Errorf("lifecycle defaults = delay %v connect %v ratio set %v", o.shutdownDelay, o.dbConnectTimeout, o.traceSampleRatioSet)
	}
	if o, _ := parseServe([]string{"--trace-sample-ratio", "0.5"}, io.Discard); o == nil || !o.traceSampleRatioSet {
		t.Error("an explicit --trace-sample-ratio is not marked as set, so OTEL_TRACES_SAMPLER would win")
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
		"delay past the drain":      {[]string{"--shutdown-timeout", "10s", "--shutdown-delay", "8s"}, "--shutdown-delay"},
		"negative delay":            {[]string{"--shutdown-delay", "-1s"}, "--shutdown-delay"},
		"negative connect timeout":  {[]string{"--db-connect-timeout", "-1s"}, "--db-connect-timeout"},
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

// newShutdownApp builds an app with only what shutdown touches: the API server (for Drain),
// a store, a history with no watch loop, telemetry with no export and a logger into logs.
func newShutdownApp(t *testing.T, st store.Store, logs io.Writer) *app {
	t.Helper()
	res, err := obs.NewResource(context.Background(), obs.ResourceOptions{Service: "consent", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	tel, err := obs.Setup(context.Background(), obs.Options{Resource: res, Getenv: func(string) string { return "" }, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	return &app{st: st, history: config.NewHistoryFrom(), srv: &api.Server{Log: log}, log: log, tel: tel,
		bg: context.Background(), stopBG: func() {}, exit: func(int) { t.Error("exit called") }}
}

// phasesLogged returns the shutdown phases in the order they were logged.
func phasesLogged(t *testing.T, logs string) []string {
	t.Helper()
	var phases []string
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var rec struct{ Msg, Phase string }
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if strings.HasPrefix(rec.Msg, "serve shutdown phase") {
			phases = append(phases, rec.Phase)
		}
	}
	return phases
}

// TestShutdownRunsPhasesInOrder checks the whole sequence: /readyz turns 503 while the
// instance still serves (during the delay), a request in flight finishes, then the jobs stop,
// the database closes and telemetry flushes last.
func TestShutdownRunsPhasesInOrder(t *testing.T) {
	st := &recordingStore{}
	var logs syncBuffer
	a := newShutdownApp(t, st, &logs)
	var jobsStopped atomic.Bool
	a.stopBG = func() { jobsStopped.Store(true) }
	var wg sync.WaitGroup
	wg.Go(func() {
		for !jobsStopped.Load() { // a background task that runs until the jobs phase stops it
			time.Sleep(5 * time.Millisecond)
		}
		if st.closed.Load() {
			t.Error("the database closed before the background tasks stopped")
		}
	})

	entered, release := make(chan struct{}), make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		_, _ = w.Write([]byte("done"))
	})
	mux.Handle("/", a.srv.Handler())
	srv := &http.Server{Handler: mux}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	base := "http://" + ln.Addr().String()

	slow := make(chan string, 1)
	go func() {
		resp, err := http.Get(base + "/slow")
		if err != nil {
			slow <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		slow <- string(b)
	}()
	<-entered

	done := make(chan error, 1)
	go func() {
		done <- a.shutdown(shutdownPlan{timeout: 5 * time.Second, delay: 300 * time.Millisecond}, []*http.Server{srv}, &wg)
	}()

	fresh := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	var ready int
	for i := 0; i < 50 && ready != http.StatusServiceUnavailable; i++ {
		if resp, err := fresh.Get(base + "/readyz"); err == nil {
			ready = resp.StatusCode
			resp.Body.Close()
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ready != http.StatusServiceUnavailable {
		t.Errorf("readyz during the delay = %d, want 503 while the listener still serves", ready)
	}
	time.Sleep(400 * time.Millisecond) // past the delay: the http phase now waits for /slow
	if jobsStopped.Load() {
		t.Error("jobs stopped while a request was still in flight")
	}
	close(release)
	if got := <-slow; got != "done" {
		t.Errorf("in-flight request = %q, want it to finish", got)
	}
	if err := <-done; err != nil {
		t.Fatalf("shutdown = %v", err)
	}
	want := []string{"readiness", "delay", "http", "jobs", "database", "telemetry"}
	if got := phasesLogged(t, logs.String()); !slices.Equal(got, want) {
		t.Errorf("phases = %v, want %v\n%s", got, want, logs.String())
	}
	if !st.closed.Load() {
		t.Error("store not closed")
	}
}

// TestShutdownStaysWithinBudget blocks the jobs and the store close: shutdown still returns
// within --shutdown-timeout, reports the timeout, and still runs the telemetry phase.
func TestShutdownStaysWithinBudget(t *testing.T) {
	st := &slowCloseStore{release: make(chan struct{})}
	defer close(st.release)
	var logs syncBuffer
	a := newShutdownApp(t, st, &logs)
	var wg sync.WaitGroup
	stuck := make(chan struct{})
	defer close(stuck)
	wg.Go(func() { <-stuck })

	const budget = 200 * time.Millisecond
	start := time.Now()
	err := a.shutdown(shutdownPlan{timeout: budget}, nil, &wg)
	took := time.Since(start)
	if !errors.Is(err, errShutdownTimeout) {
		t.Errorf("err = %v, want errShutdownTimeout", err)
	}
	if took > budget+budget/2 {
		t.Errorf("shutdown took %v with stuck jobs and Close, want about %v", took, budget)
	}
	if got := phasesLogged(t, logs.String()); len(got) != 6 || got[5] != "telemetry" {
		t.Errorf("phases = %v", got)
	}
	if !strings.Contains(logs.String(), `"phase":"database"`) || !strings.Contains(logs.String(), "serve shutdown phase errored") {
		t.Errorf("timeouts not logged:\n%s", logs.String())
	}
}

func TestSecondSignalExits(t *testing.T) {
	a := newShutdownApp(t, &recordingStore{}, io.Discard)
	code := make(chan int, 1)
	a.exit = func(c int) { code <- c }
	stop := a.exitOnSecondSignal()
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-code:
		if c != 1 {
			t.Errorf("exit code %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second signal did not exit")
	}
}

func TestConnectStoreRetriesThenGivesUp(t *testing.T) {
	var logs syncBuffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	o := postgres.Options{URL: fmt.Sprintf("postgres://u@127.0.0.1:%d/x?connect_timeout=1&sslmode=disable", freePort())}
	start := time.Now()
	_, err := connectStore(context.Background(), o, 1200*time.Millisecond, log)
	if !errors.Is(err, postgres.ErrUnreachable) || !strings.Contains(err.Error(), "gave up after") {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took < time.Second || took > 5*time.Second {
		t.Errorf("retried for %v, want about the 1.2s budget", took)
	}
	if n := strings.Count(logs.String(), "serve database unreachable, retrying"); n < 2 {
		t.Errorf("%d retries logged:\n%s", n, logs.String())
	}
	if _, err := connectStore(context.Background(), postgres.Options{URL: "::not a url::"}, time.Minute, log); err == nil || errors.Is(err, postgres.ErrUnreachable) {
		t.Errorf("a bad URL is retried or accepted: %v", err)
	}
}

// recordingStore records Close.
type recordingStore struct {
	store.Store
	closed atomic.Bool
}

func (s *recordingStore) Close() { s.closed.Store(true) }

// syncBuffer is a bytes.Buffer safe for concurrent writers.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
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
