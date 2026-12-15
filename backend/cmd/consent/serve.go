package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lattiq/consent/backend/internal/api"
	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/jobs"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/postgres"
)

// configPoll is how often an instance re-reads the config versions in case a NOTIFY was missed.
const configPoll = 30 * time.Second

var errShutdownTimeout = errors.New("requests or background jobs did not stop within --shutdown-timeout")

// serveOptions is the parsed command line of "consent serve".
type serveOptions struct {
	addr, metricsAddr, dbURL, replicaURL, signingKeyURI, cfgFile, contentDir string
	oidc                                                                     *auth.OIDC
	shutdownTimeout, shutdownDelay, dbConnectTimeout                         time.Duration
	timeouts                                                                 httpTimeouts
	dbMaxConns                                                               int
	dbConnMaxLifetime, dbConnMaxIdleTime                                     time.Duration
	logLevel, logFormat, environment                                         string
	otlpEndpoint                                                             string
	traceSampleRatio                                                         float64
	traceSampleRatioSet                                                      bool // given by flag or CONSENT_TRACE_SAMPLE_RATIO, so it beats OTEL_TRACES_SAMPLER
	rateLimits                                                               api.RateLimits
	printConfig, docs                                                        bool
	resolved                                                                 map[string]string // every flag after environment and command line, for --print-config
	known                                                                    map[string]bool   // environment variables some command reads
}

// httpTimeouts are the limits of both listeners.
type httpTimeouts struct{ read, write, idle time.Duration }

// Defaults and floors for the listener timeouts. The write timeout must outlast a request's own
// deadline, or the server would cut a response the handler is still allowed to produce.
const (
	defaultReadTimeout  = 30 * time.Second
	defaultWriteTimeout = api.RequestTimeout + 15*time.Second
	defaultIdleTimeout  = 2 * time.Minute
	minTimeout          = time.Second
)

func parseServe(args []string, stderr io.Writer) (*serveOptions, error) {
	f := newFlags("serve", "", "Run the API, the admin listener and the background jobs. Run \"consent migrate\" first.", stderr)
	var (
		oidcIssuer  = f.str("oidc-issuer", "", "OIDC issuer URL; enables staff tokens and requires --oidc-audience")
		oidcAud     = f.str("oidc-audience", "", "audience staff tokens must be issued for")
		rolesClaim  = f.str("roles-claim", "roles", "claim holding staff roles; a dotted name descends into objects")
		addr        = f.str("addr", ":8080", "API listen address")
		metricsAddr = f.str("metrics-addr", "127.0.0.1:8081", "admin listen address serving /metrics; keep it private")
		dbURL       = f.str("db-url", "", "Postgres URL of the primary, connecting as the app role")
		replicaURL  = f.str("replica-url", "", "optional Postgres URL of a read replica for listings, stats and exports")
		keyURI      = f.str("signing-key-uri", "", "where the Ed25519 signing key is: file://<path> or env://<NAME>, either holding a PKCS#8 PEM")
		keyFile     = f.str("signing-key-file", "", "path to the PEM signing key; same as --signing-key-uri file://<path>")
		cfgFile     = f.str("config", "", "fiduciary config file, published on start only if no version exists")
		contentDir  = f.str("content-dir", "", "shipped content directory; default is the copy in the binary")
		shutdown    = f.dur("shutdown-timeout", 25*time.Second, "whole budget of a graceful shutdown after SIGTERM or SIGINT; a fifth of it is kept for closing the database and flushing telemetry")
		shutDelay   = f.dur("shutdown-delay", 0, "after SIGTERM, keep serving this long with /readyz answering 503 so the load balancer stops routing here; below four fifths of --shutdown-timeout")
		readTO      = f.dur("read-timeout", defaultReadTimeout, "longest time to read a whole request, at least 1s")
		writeTO     = f.dur("write-timeout", defaultWriteTimeout, "longest time to write a response, at least "+api.RequestTimeout.String()+" (the request deadline)")
		idleTO      = f.dur("idle-timeout", defaultIdleTimeout, "longest wait for the next request on a kept-alive connection, at least 1s")
		connectTO   = f.dur("db-connect-timeout", 30*time.Second, "at startup, keep retrying an unreachable database for this long; 0 tries once")
		maxConns    = f.num("db-max-conns", 0, "connections per Postgres pool, the replica's too; 0 uses the pgx default of max(4, CPUs)")
		maxLife     = f.dur("db-conn-max-lifetime", 0, "retire a pooled connection after this long; 0 uses the pgx default of 1h")
		maxIdle     = f.dur("db-conn-max-idle-time", 0, "close a pooled connection idle this long; 0 uses the pgx default of 30m")
		logLevel    = f.str("log-level", "info", "log level: debug, info, warn or error; debug adds one line per successful request")
		logFormat   = f.str("log-format", "json", "log format: json or text")
		environment = f.str("environment", "", "deployment name, such as staging: deployment.environment.name on logs, traces and metrics")
		otlp        = f.str("otlp-endpoint", "", "OTLP collector base URL, such as http://localhost:4318; turns on trace and metric export and wins over OTEL_EXPORTER_OTLP_ENDPOINT")
		sample      = f.float("trace-sample-ratio", 0.1, "fraction of new traces recorded, 0 to 1; a caller's sampled traceparent is always followed")
		ipRate      = f.float("rate-limit-ip", 0, "requests per second allowed from one client address before authentication; 0 is off")
		ipBurst     = f.num("rate-limit-ip-burst", 0, "burst for --rate-limit-ip; default is twice the rate, at least 1")
		callerRate  = f.float("rate-limit-caller", 0, "requests per second allowed for one system or staff subject after authentication; 0 is off")
		callerBurst = f.num("rate-limit-caller-burst", 0, "burst for --rate-limit-caller; default is twice the rate, at least 1")
		ipHeader    = f.str("rate-limit-ip-header", "", "header a trusted proxy sets with the client address, such as X-Real-IP; the last address in it is used. Empty uses the connection's address")
		docs        = f.toggle("docs", false, "serve the API reference with Try it at /docs; it loads a pinned script from cdn.jsdelivr.net")
		printConfig = f.toggle("print-config", false, "print the resolved settings as JSON, secrets redacted, and exit")
	)
	if _, err := f.parse(args, 0); err != nil {
		return nil, err
	}
	if *dbURL == "" {
		return nil, errors.New("--db-url or CONSENT_DB_URL is required")
	}
	if *keyURI != "" && *keyFile != "" {
		return nil, errors.New("give --signing-key-uri or --signing-key-file, not both")
	}
	if *keyFile != "" {
		*keyURI = "file://" + *keyFile
	}
	o := serveOptions{addr: *addr, metricsAddr: *metricsAddr, dbURL: *dbURL, replicaURL: *replicaURL, signingKeyURI: *keyURI,
		cfgFile: *cfgFile, contentDir: *contentDir, shutdownTimeout: *shutdown, shutdownDelay: *shutDelay, dbConnectTimeout: *connectTO,
		timeouts:   httpTimeouts{read: *readTO, write: *writeTO, idle: *idleTO},
		dbMaxConns: *maxConns, dbConnMaxLifetime: *maxLife, dbConnMaxIdleTime: *maxIdle,
		logLevel: *logLevel, logFormat: *logFormat, environment: *environment,
		otlpEndpoint: *otlp, traceSampleRatio: *sample, printConfig: *printConfig, docs: *docs,
		rateLimits: api.RateLimits{
			IP: limitOf(*ipRate, *ipBurst), Caller: limitOf(*callerRate, *callerBurst), IPHeader: *ipHeader,
		}}
	if err := o.validate(); err != nil {
		return nil, err
	}
	if *oidcIssuer != "" {
		o.oidc = &auth.OIDC{Issuer: *oidcIssuer, Audience: *oidcAud, RolesClaim: *rolesClaim}
		if err := o.oidc.Validate(); err != nil {
			return nil, fmt.Errorf("--oidc-issuer: %w (set --oidc-audience)", err)
		}
	}
	_, o.traceSampleRatioSet = os.LookupEnv(envName("trace-sample-ratio"))
	f.Visit(func(fl *flag.Flag) { o.traceSampleRatioSet = o.traceSampleRatioSet || fl.Name == "trace-sample-ratio" })
	o.resolved = map[string]string{}
	f.VisitAll(func(fl *flag.Flag) { o.resolved[fl.Name] = redact(fl.Name, fl.Value.String()) })
	o.known = knownEnv(f)
	return &o, nil
}

// limitOf builds a token bucket; the burst defaults to twice the rate so short spikes pass.
func limitOf(rate float64, burst int) api.Limit {
	if burst <= 0 {
		burst = max(1, int(math.Ceil(2*rate)))
	}
	return api.Limit{Rate: rate, Burst: burst}
}

// validate rejects settings that cannot work.
func (o *serveOptions) validate() error {
	t := o.timeouts
	switch {
	case t.read < minTimeout:
		return fmt.Errorf("--read-timeout %v is below the minimum %v", t.read, minTimeout)
	case t.idle < minTimeout:
		return fmt.Errorf("--idle-timeout %v is below the minimum %v", t.idle, minTimeout)
	case t.write < api.RequestTimeout:
		return fmt.Errorf("--write-timeout %v is below the request deadline %v; responses would be cut off", t.write, api.RequestTimeout)
	case o.shutdownTimeout <= 0:
		return errors.New("--shutdown-timeout must be positive")
	case o.shutdownDelay < 0 || o.shutdownDelay >= o.shutdownTimeout-o.shutdownTimeout/reserveDivisor:
		return fmt.Errorf("--shutdown-delay %v must be at least 0 and below four fifths of --shutdown-timeout (%v)", o.shutdownDelay, o.shutdownTimeout-o.shutdownTimeout/reserveDivisor)
	case o.dbConnectTimeout < 0:
		return errors.New("--db-connect-timeout cannot be negative")
	case o.dbMaxConns < 0 || o.dbConnMaxLifetime < 0 || o.dbConnMaxIdleTime < 0:
		return errors.New("--db-max-conns, --db-conn-max-lifetime and --db-conn-max-idle-time cannot be negative")
	case o.rateLimits.IP.Rate < 0 || o.rateLimits.Caller.Rate < 0:
		return errors.New("--rate-limit-ip and --rate-limit-caller cannot be negative")
	case o.traceSampleRatio < 0 || o.traceSampleRatio > 1:
		return fmt.Errorf("--trace-sample-ratio %v is not between 0 and 1", o.traceSampleRatio)
	}
	if _, err := obs.ParseLevel(o.logLevel); err != nil {
		return fmt.Errorf("--log-level: %w", err)
	}
	if f := strings.ToLower(o.logFormat); f != "json" && f != "text" {
		return fmt.Errorf("--log-format %q is not json or text", o.logFormat)
	}
	return nil
}

// dsnPassword matches a password in a keyword/value connection string, quoted or bare.
var dsnPassword = regexp.MustCompile(`(?i)(\b(?:ssl)?password\s*=\s*)('(?:\\.|[^'\\])*'|\S+)`)

// redact hides the password in a database URL or keyword/value connection string; every other
// setting is safe to print.
func redact(name, value string) string {
	if name != "db-url" && name != "replica-url" || value == "" {
		return value
	}
	if !strings.HasPrefix(value, "postgres://") && !strings.HasPrefix(value, "postgresql://") {
		return dsnPassword.ReplaceAllString(value, "${1}xxxxx")
	}
	u, err := url.Parse(value)
	if err != nil {
		return "[unparseable, hidden]"
	}
	if _, has := u.User.Password(); has {
		u.User = url.UserPassword(u.User.Username(), "xxxxx")
	}
	q := u.Query()
	for _, k := range []string{"password", "sslpassword"} {
		if q.Has(k) {
			q.Set(k, "xxxxx")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// otherCommands declare the flags of the commands other than serve that have flags of their own.
var otherCommands = []func(*flags){
	func(f *flags) { declareMigrate(f) },
	func(f *flags) { declareAPIKey(f) },
	func(f *flags) { declarePublish(f) },
	func(f *flags) { declareExport(f) },
}

// knownEnv is the set of CONSENT_ variables some command reads: the flags of f (serve), those of
// the other commands, and CONSENT_SIGNING_KEY, which loadSigner reads.
func knownEnv(f *flags) map[string]bool {
	known := map[string]bool{"CONSENT_SIGNING_KEY": true}
	collect := func(f *flags) {
		for _, n := range f.names {
			known[envName(n)] = true
		}
	}
	collect(f)
	for _, declare := range otherCommands {
		other := newFlags("", "", "", io.Discard)
		declare(other)
		collect(other)
	}
	return known
}

// warnUnknownEnv logs each CONSENT_ variable no command reads, which is usually a misspelling.
// Only the name is logged.
func warnUnknownEnv(ctx context.Context, log *slog.Logger, environ []string, known map[string]bool) {
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "CONSENT_") && !known[name] {
			log.WarnContext(ctx, "serve unknown environment variable ignored", "name", name)
		}
	}
}

// app is everything serve runs: the store, the engine, the HTTP handlers and the job runner.
type app struct {
	st      store.Store
	history *config.History
	src     config.Source
	srv     *api.Server
	runner  *jobs.Runner
	log     *slog.Logger
	tel     *obs.Telemetry
	// bg is the context of the background work (config watch and poll, jobs). It outlives the
	// signal so requests in flight keep fresh config; the jobs phase of shutdown cancels it.
	bg     context.Context
	stopBG context.CancelFunc
	// exit ends the process when a second signal arrives during shutdown; os.Exit by default.
	exit func(code int)
}

// openApp loads the signing key and content, connects to Postgres (retrying while it is
// unreachable), checks the schema and the key, loads the config versions and builds the
// handlers. Nothing listens yet.
func openApp(ctx context.Context, o *serveOptions, log *slog.Logger, tel *obs.Telemetry) (*app, error) {
	signer, err := loadSigner(o.signingKeyURI)
	if err != nil {
		return nil, err
	}
	content, err := loadContent(o.contentDir)
	if err != nil {
		return nil, fmt.Errorf("content: %w", err)
	}
	tracers := map[string]*obs.PGXTracer{}
	for _, pool := range []string{"primary", "replica"} {
		if tracers[pool], err = obs.NewPGXTracer(tel.MeterProvider(), pool); err != nil {
			return nil, err
		}
	}
	pg := postgres.Options{URL: o.dbURL, ReplicaURL: o.replicaURL, MaxConns: o.dbMaxConns,
		MaxConnLifetime: o.dbConnMaxLifetime, MaxConnIdleTime: o.dbConnMaxIdleTime,
		Tracer: func(pool string) pgx.QueryTracer { return tracers[pool] }}
	st, err := connectStore(ctx, pg, o.dbConnectTimeout, log)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	if err := requireRegisteredKey(ctx, st, signer); err != nil {
		st.Close()
		return nil, err
	}
	bg, stopBG := context.WithCancel(context.WithoutCancel(ctx))
	fail := func(err error) (*app, error) {
		stopBG()
		st.Close()
		return nil, err
	}
	src := &countingSource{Source: st}
	history, err := config.NewHistory(bg, src)
	if err != nil {
		return fail(fmt.Errorf("load config versions: %w", err))
	}
	metrics, err := api.NewMetrics(tel, history, st)
	if err != nil {
		return fail(fmt.Errorf("metrics: %w", err))
	}
	src.onError = metrics.ConfigReloadFailed
	eng := &engine.Engine{Store: st, Config: history, Signer: signer, Labels: content.Labels}
	if o.cfgFile != "" && history.Current() == nil {
		if err := bootstrap(ctx, eng, o.cfgFile, content, log); err != nil {
			return fail(err)
		}
	}
	return &app{
		st: st, history: history, src: src, log: log, tel: tel, bg: bg, stopBG: stopBG, exit: os.Exit,
		srv: &api.Server{Engine: eng, Store: st, Auth: &auth.Authenticator{Keys: st, OIDC: o.oidc}, Metrics: metrics, Log: log,
			Version: version, RateLimits: o.rateLimits, Docs: o.docs},
		runner: &jobs.Runner{Store: st, Engine: eng, Recorder: metrics, Log: log},
	}, nil
}

// Backoff between connection attempts at startup.
const (
	connectBackoffMin = 500 * time.Millisecond
	connectBackoffMax = 5 * time.Second
)

// connectStore opens the store, retrying with exponential backoff for up to wait while Postgres is
// unreachable, so instances started together with their database come up without a crash loop.
// Schema and credential errors are not retried. ctx ending (a signal) stops the retries.
func connectStore(ctx context.Context, o postgres.Options, wait time.Duration, log *slog.Logger) (store.Store, error) {
	deadline := time.Now().Add(wait)
	backoff := connectBackoffMin
	for attempt := 1; ; attempt++ {
		st, err := postgres.Open(ctx, o)
		if err == nil || !errors.Is(err, postgres.ErrUnreachable) || ctx.Err() != nil {
			return st, err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, fmt.Errorf("gave up after %d attempt(s) in %v (--db-connect-timeout): %w", attempt, wait, err)
		}
		pause := min(backoff, left)
		log.WarnContext(ctx, "serve database unreachable, retrying", "attempt", attempt, "retry_in", pause, "error", err)
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(pause):
		}
		backoff = min(2*backoff, connectBackoffMax)
	}
}

func serve(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	started := time.Now()
	o, err := parseServe(args, stderr)
	if err != nil {
		return err
	}
	if o.printConfig {
		return printConfig(stdout, o)
	}
	res, err := obs.NewResource(ctx, obs.ResourceOptions{Service: "consent", Version: version, Environment: o.environment})
	if err != nil {
		return err
	}
	service, ver, env := obs.Identity(res)
	log, err := obs.NewLogger(stdout, obs.LogOptions{Level: o.logLevel, Format: o.logFormat, Service: service, Version: ver, Environment: env})
	if err != nil {
		return err
	}
	warnUnknownEnv(ctx, log, os.Environ(), o.known)
	tel, err := obs.Setup(ctx, obs.Options{Resource: res, OTLPEndpoint: o.otlpEndpoint, SampleRatio: o.traceSampleRatio,
		SampleRatioSet: o.traceSampleRatioSet, Log: log})
	if err != nil {
		return err
	}
	a, err := openApp(ctx, o, log, tel)
	if err != nil {
		flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.shutdownTimeout/reserveDivisor)
		defer cancel()
		_ = tel.Shutdown(flush)
		return err
	}
	return a.run(ctx, o, started)
}

// printConfig writes the resolved settings as JSON.
func printConfig(w io.Writer, o *serveOptions) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(o.resolved)
}

// reserveDivisor sets the share of --shutdown-timeout kept for closing the database and
// flushing telemetry: one fifth. Draining requests and jobs may take the other four fifths.
const reserveDivisor = 5

// run starts the background work and both listeners, serves until ctx ends (SIGINT or SIGTERM)
// or a listener fails, then shuts down. A second signal during shutdown exits at once.
func (a *app) run(ctx context.Context, o *serveOptions, started time.Time) error {
	var wg sync.WaitGroup
	wg.Go(func() { a.supervise(a.bg, "config poller", func() { pollConfig(a.bg, a.history, a.src, a.log) }) })
	wg.Go(func() {
		a.supervise(a.bg, "job runner", func() {
			if err := a.runner.Run(a.bg); err != nil {
				a.log.ErrorContext(a.bg, "jobs.Runner Run errored", "error", err)
			}
		})
	})
	plan := shutdownPlan{timeout: o.shutdownTimeout, delay: o.shutdownDelay}
	servers := []*http.Server{newHTTPServer(o.addr, a.srv.Handler(), o.timeouts), newHTTPServer(o.metricsAddr, a.srv.AdminHandler(), o.timeouts)}
	errc := make(chan error, len(servers))
	for i, s := range servers {
		ln, err := net.Listen("tcp", s.Addr)
		if err != nil {
			plan.delay = 0
			return errors.Join(err, a.shutdown(plan, servers[:i], &wg))
		}
		go func() { errc <- s.Serve(ln) }()
	}
	tracing, traceProto := a.tel.Tracing()
	push, pushProto := a.tel.MetricsPush()
	a.log.InfoContext(ctx, "serve listening", "addr", o.addr, "metrics_addr", o.metricsAddr, "config_version", configVersion(a.history),
		"oidc", o.oidc != nil, "tracing", tracing, "trace_protocol", traceProto, "metrics_push", push, "metrics_protocol", pushProto,
		"rate_limit", o.rateLimits.IP.Rate > 0 || o.rateLimits.Caller.Rate > 0, "startup", time.Since(started))

	var cause error
	select {
	case cause = <-errc:
		plan.delay = 0 // a listener died: nothing to drain towards
		a.log.ErrorContext(ctx, "serve listener failed", "error", cause)
	case <-ctx.Done():
	}
	stopWatch := a.exitOnSecondSignal()
	defer stopWatch()
	return errors.Join(cause, a.shutdown(plan, servers, &wg))
}

// exitOnSecondSignal makes a further SIGINT or SIGTERM end the process at once, for an operator
// who does not want to wait for the drain. It returns the function that stops watching.
func (a *app) exitOnSecondSignal() (stop func()) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case s := <-sig:
			a.log.ErrorContext(context.Background(), "serve second signal, exiting without finishing shutdown", "signal", s.String())
			a.exit(1)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sig)
		close(done)
	}
}

// shutdownPlan is the budget of a graceful shutdown.
type shutdownPlan struct {
	timeout time.Duration // --shutdown-timeout: the whole sequence
	delay   time.Duration // --shutdown-delay: keep serving while the load balancer sees 503
}

// shutdownPhase is one step of the shutdown sequence, bounded by its deadline.
type shutdownPhase struct {
	name     string
	deadline time.Time
	run      func(ctx context.Context) error
}

// shutdown stops the instance in order, all within plan.timeout:
//
//  1. readiness: /readyz answers 503, so the load balancer stops routing new requests here;
//  2. delay: keep serving for plan.delay while the load balancer notices;
//  3. http: stop accepting connections and let requests in flight finish;
//  4. jobs: stop the job runner (releasing the leader lock) and the config watch and poll;
//  5. database: close the pools;
//  6. telemetry: flush and stop the tracer and meter providers, last so the earlier phases are recorded.
//
// Phases 1 to 4 share four fifths of the budget; the database and telemetry get the last fifth
// between them, so a slow drain never stops the flush. Each phase is logged with its duration.
// It reports errShutdownTimeout when requests or jobs did not stop in time.
func (a *app) shutdown(plan shutdownPlan, servers []*http.Server, wg *sync.WaitGroup) error {
	start := time.Now()
	end := start.Add(plan.timeout)
	drainEnd := end.Add(-plan.timeout / reserveDivisor)
	dbEnd := drainEnd.Add(plan.timeout / reserveDivisor / 2)
	a.log.InfoContext(context.Background(), "serve shutdown started", "timeout", plan.timeout, "delay", plan.delay)
	var timedOut bool
	phases := []shutdownPhase{
		{"readiness", drainEnd, func(context.Context) error { a.srv.Drain(); return nil }},
		{"delay", drainEnd, func(ctx context.Context) error {
			if plan.delay <= 0 {
				return nil
			}
			select {
			case <-time.After(plan.delay):
			case <-ctx.Done():
			}
			return nil
		}},
		{"http", drainEnd, func(ctx context.Context) error {
			var sw sync.WaitGroup
			var late atomic.Bool
			for _, s := range servers {
				sw.Go(func() {
					if s.Shutdown(ctx) != nil {
						late.Store(true)
						_ = s.Close()
					}
				})
			}
			sw.Wait()
			if late.Load() {
				timedOut = true
				return errors.New("requests still in flight were cut off")
			}
			return nil
		}},
		{"jobs", drainEnd, func(ctx context.Context) error {
			a.stopBG()
			if !waitFor(ctx, func() { wg.Wait(); <-a.history.Stopped() }) {
				timedOut = true
				return errors.New("background jobs still running")
			}
			return nil
		}},
		{"database", dbEnd, func(ctx context.Context) error {
			if !waitFor(ctx, a.st.Close) {
				return errors.New("pool close timed out; a connection is still in use")
			}
			return nil
		}},
		{"telemetry", end, a.tel.Shutdown},
	}
	for _, p := range phases {
		ctx, cancel := context.WithDeadline(context.Background(), p.deadline)
		began := time.Now()
		err := p.run(ctx)
		cancel()
		if err != nil {
			a.log.WarnContext(ctx, "serve shutdown phase errored", "phase", p.name, "took", time.Since(began), "error", err)
			continue
		}
		a.log.InfoContext(ctx, "serve shutdown phase completed", "phase", p.name, "took", time.Since(began))
	}
	a.log.InfoContext(context.Background(), "serve stopped", "took", time.Since(start))
	if timedOut {
		return errShutdownTimeout
	}
	return nil
}

// waitFor runs fn in its own goroutine and reports whether it returned before ctx ended. When it
// did not, fn keeps running and the caller moves on: the process is about to exit.
func waitFor(ctx context.Context, fn func()) bool {
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// supervise runs fn, and runs it again after a pause if it panics, so a bug in one background
// task is logged with its stack and does not take the process down. It returns when fn returns
// normally or ctx ends.
func (a *app) supervise(ctx context.Context, name string, fn func()) {
	for {
		if !a.recovering(ctx, name, fn) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(jobs.LeadRetry):
		}
	}
}

// recovering runs fn and reports whether it panicked.
func (a *app) recovering(ctx context.Context, name string, fn func()) (panicked bool) {
	defer func() {
		if p := recover(); p != nil {
			panicked = true
			a.log.ErrorContext(ctx, "serve background task panicked", "task", name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		}
	}()
	fn()
	return false
}

func newHTTPServer(addr string, h http.Handler, t httpTimeouts) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h,
		ReadHeaderTimeout: min(10*time.Second, t.read),
		ReadTimeout:       t.read,
		WriteTimeout:      t.write,
		IdleTimeout:       t.idle,
		MaxHeaderBytes:    32 << 10,
	}
}

func configVersion(h *config.History) int {
	if cur := h.Current(); cur != nil {
		return cur.Number
	}
	return 0
}

// loadSigner opens the signing key a URI names, else the PEM in CONSENT_SIGNING_KEY. The process
// does not start without one. [design section 17]
func loadSigner(uri string) (sign.Signer, error) {
	switch {
	case uri != "":
		return sign.Open(uri)
	case os.Getenv("CONSENT_SIGNING_KEY") != "":
		return sign.FromEnv("CONSENT_SIGNING_KEY")
	}
	return nil, errors.New("no signing key: set --signing-key-uri (CONSENT_SIGNING_KEY_URI), --signing-key-file (CONSENT_SIGNING_KEY_FILE) or CONSENT_SIGNING_KEY; create one with \"consent keys create signing\"")
}

// requireRegisteredKey refuses to start with a key whose public half the database does not list
// as active, since nothing it signed could be verified through /v1/jwks.
func requireRegisteredKey(ctx context.Context, st store.Keys, signer sign.Signer) error {
	keys, err := st.SigningKeys(ctx)
	if err != nil {
		return fmt.Errorf("signing keys: %w", err)
	}
	if !slices.ContainsFunc(keys, func(k store.SigningKey) bool { return k.KID == signer.KID() && k.RetiredAt.IsZero() }) {
		return fmt.Errorf("signing key %s is not registered as active in this database; create it with \"consent keys create signing\"", signer.KID())
	}
	return nil
}

// bootstrap publishes the config file as version 1. Another instance may win the race; its
// version is then the one in force.
func bootstrap(ctx context.Context, eng *engine.Engine, path string, content *config.Content, log *slog.Logger) error {
	bundle, err := render(path, content, nil)
	if err != nil {
		return err
	}
	v, _, err := eng.Publish(ctx, engine.Caller{Subject: "bootstrap"}, 0, *bundle)
	if errors.Is(err, store.ErrConflict) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("publish %s: %w", path, err)
	}
	log.InfoContext(ctx, "serve published initial config", "version", v.Number, "hash", v.Hash)
	return nil
}

// render loads the config file and renders its bundle, reporting every finding.
func render(path string, content *config.Content, prev *config.Version) (*config.Bundle, error) {
	file, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	if findings := config.Validate(file, prev); len(findings) > 0 {
		return nil, findingsError(path, findings)
	}
	bundle, findings, err := config.Render(file, filepath.Dir(path), content)
	if err != nil {
		return nil, err
	}
	if len(findings) == 0 {
		findings = config.ValidateBundle(bundle, prev, content.Labels)
	}
	if len(findings) > 0 {
		return nil, findingsError(path, findings)
	}
	return bundle, nil
}

type findingsErr struct {
	path     string
	findings []config.Finding
}

func findingsError(path string, f []config.Finding) error { return &findingsErr{path, f} }

func (e *findingsErr) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d problem(s)", e.path, len(e.findings))
	for _, f := range e.findings {
		fmt.Fprintf(&b, "\n  %s: %s", f.Path, f.Message)
	}
	return b.String()
}

// pollConfig reloads the config versions every configPoll in case a NOTIFY was missed.
func pollConfig(ctx context.Context, h *config.History, src config.Source, log *slog.Logger) {
	tick := time.NewTicker(configPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := h.Reload(ctx, src); err != nil && ctx.Err() == nil {
				log.WarnContext(ctx, "serve config reload errored", "error", err) // also counted by src and shown by /readyz
			}
		}
	}
}

// countingSource counts failed reloads for consent_config_reload_errors_total.
type countingSource struct {
	config.Source
	onError func()
}

func (c *countingSource) Versions(ctx context.Context) ([]config.Version, error) {
	v, err := c.Source.Versions(ctx)
	if err != nil && c.onError != nil {
		c.onError()
	}
	return v, err
}
