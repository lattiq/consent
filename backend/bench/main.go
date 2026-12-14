// Command bench measures a real consent server on a real Postgres.
//
// It builds cmd/consent, starts an embedded Postgres 16, migrates it, serves the lending example
// as a separate process, seeds principals through POST /v1/captures for a fixed time, then
// measures single checks, batch checks, captures and feed reads over HTTP. Run it from the
// repository root: go run ./bench. See bench/README.md.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	seedFor   = flag.Duration("seed", 4*time.Minute, "how long to seed principals")
	measure   = flag.Duration("measure", 20*time.Second, "how long each measurement runs")
	workers   = flag.Int("workers", 16, "concurrent clients for seeding and the loaded measurements")
	buffers   = flag.String("shared-buffers", "512MB", "Postgres shared_buffers")
	keepDir   = flag.String("dir", "", "working directory; default is a new temporary directory, removed at exit")
	purposes5 = []string{"loan-offers-sms", "partner-cross-sell", "loan-underwriting", "account-servicing", "loan-offers-sms"}
)

type result struct {
	Name     string
	Clients  int
	Requests int
	Errors   int
	Duration time.Duration
	P50, P99 time.Duration
	Max      time.Duration
}

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func progress(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	dir := *keepDir
	if dir == "" {
		var err error
		if dir, err = os.MkdirTemp("", "clm-bench-"); err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
	}
	d, err := deploy(ctx, dir)
	if err != nil {
		return err
	}
	defer d.stop()

	c := &client{base: d.base, http: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *workers * 2, MaxConnsPerHost: *workers * 2}}, capKey: d.capKey, smsKey: d.smsKey}
	if err := c.loadNotice(); err != nil {
		return err
	}
	progress("seeding for %s with %d clients", *seedFor, *workers)
	seeded, seedResult := c.seed(ctx, *seedFor, *workers)
	progress("seeded %d principals", seeded)
	pool, err := pgxpool.New(ctx, d.dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := c.waitSequenced(ctx, pool); err != nil {
		return err
	}
	if *measure == 0 {
		return nil
	}

	workloads, err := c.workloads(seeded)
	if err != nil {
		return err
	}
	results := []result{seedResult}
	for _, w := range workloads {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		progress("measuring %s, %d client(s)", w.name, w.clients)
		results = append(results, drive(ctx, w.name, w.clients, *measure, w.fn))
	}

	var principals, events int64
	var size string
	for query, dst := range map[string]any{
		`SELECT count(*) FROM principals`:                     &principals,
		`SELECT count(*) FROM events`:                         &events,
		`SELECT pg_size_pretty(pg_database_size('postgres'))`: &size,
	} {
		if err := pool.QueryRow(ctx, query).Scan(dst); err != nil {
			return fmt.Errorf("database totals: %w", err)
		}
	}
	report(results, seeded, principals, events, size)
	return nil
}

// deployment is a running server and database to measure.
type deployment struct {
	base, dbURL, capKey, smsKey string
	stop                        func()
}

// deploy builds cmd/consent, starts Postgres in dir, migrates, creates a signing key and two API
// keys, and serves the lending example. stop undoes it in reverse order.
func deploy(ctx context.Context, dir string) (*deployment, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	progress("building cmd/consent")
	bin := filepath.Join(dir, "consent")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/consent").CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build: %w\n%s", err, out)
	}

	pgPort := freePort()
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V16).Port(uint32(pgPort)).
		BinariesPath(filepath.Join(home, ".embedded-postgres-go", "extracted")).
		RuntimePath(filepath.Join(dir, "run")).DataPath(filepath.Join(dir, "data")).
		StartParameters(map[string]string{
			"shared_buffers":       *buffers,
			"max_connections":      "200",
			"effective_cache_size": "2GB",
			"max_wal_size":         "2GB",
		}).
		Logger(io.Discard))
	progress("starting Postgres on %d", pgPort)
	if err := pg.Start(); err != nil {
		return nil, err
	}
	d := &deployment{dbURL: fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres", pgPort), stop: func() { _ = pg.Stop() }}
	fail := func(err error) (*deployment, error) { d.stop(); return nil, err }

	env := append(os.Environ(), "CONSENT_DB_URL="+d.dbURL)
	consent := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = env
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err := consent("migrate"); err != nil {
		return fail(fmt.Errorf("migrate: %w", err))
	}
	pem, err := consent("keys", "create", "signing")
	if err != nil {
		return fail(err)
	}
	keyFile := filepath.Join(dir, "signing.key")
	if err := os.WriteFile(keyFile, []byte(pem), 0o600); err != nil {
		return fail(err)
	}
	if d.capKey, err = consent("keys", "create", "api", "--system", "mobile-app", "--scopes", "capture,read"); err != nil {
		return fail(err)
	}
	if d.smsKey, err = consent("keys", "create", "api", "--system", "sms-campaigns", "--scopes", "check,feed"); err != nil {
		return fail(err)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", freePort())
	serverLog, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		return fail(err)
	}
	server := exec.CommandContext(ctx, bin, "serve", "--addr", addr, "--metrics-addr", fmt.Sprintf("127.0.0.1:%d", freePort()),
		"--signing-key-file", keyFile, "--config", "examples/lending/config.yaml")
	server.Env, server.Stdout, server.Stderr = env, serverLog, serverLog
	if err := server.Start(); err != nil {
		_ = serverLog.Close()
		return fail(err)
	}
	d.stop = func() {
		_ = server.Process.Signal(os.Interrupt)
		_ = server.Wait() // exits non-zero on SIGINT
		_ = serverLog.Close()
		_ = pg.Stop()
	}
	d.base = "http://" + addr
	if err := waitReady(ctx, d.base); err != nil {
		return fail(err)
	}
	return d, nil
}

// workload is one measured request type at a client count.
type workload struct {
	name    string
	clients int
	fn      func(string) (int, error)
}

// workloads lists what is measured: checks of one and of 100 principals, captures of new
// principals, and feed reads, each at one client and at -workers clients. Checks and the feed
// read what seeding wrote.
func (c *client) workloads(seeded int) ([]workload, error) {
	existing := c.existing(seeded)
	single := func(string) (int, error) {
		return c.post("/v1/checks", c.smsKey, map[string]any{"principals": []string{existing()}, "purposes": []string{"loan-offers-sms"}})
	}
	batch := func(string) (int, error) {
		set := map[string]bool{}
		for len(set) < 100 {
			set[existing()] = true
		}
		return c.post("/v1/checks", c.smsKey, map[string]any{"principals": keys(set), "purposes": purposes5})
	}
	if status, err := batch(""); err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("batch probe: status %d, error %v", status, err)
	}
	var next atomic.Int64
	capture := func(prefix string) (int, error) {
		return c.capture(fmt.Sprintf("%s%d", prefix, next.Add(1)), "loan-offers-sms")
	}
	head := c.head()
	feed := func(string) (int, error) {
		return c.get(fmt.Sprintf("/v1/feed?cursor=%d&limit=100", rand.Int64N(max(1, head-100))), c.smsKey)
	}
	return []workload{
		{"check, 1 principal x 1 purpose", 1, single},
		{"check, 1 principal x 1 purpose", *workers, single},
		{"check, 100 principals x 5 purposes", 1, batch},
		{"check, 100 principals x 5 purposes", *workers, batch},
		{"capture, new principal, accept 1 purpose", 1, func(string) (int, error) { return capture("M1-") }},
		{"capture, new principal, accept 1 purpose", *workers, func(string) (int, error) { return capture("M16-") }},
		{"feed read, 100 items at a random cursor", 1, feed},
		{"feed read, 100 items at a random cursor", *workers, feed},
	}, nil
}

type client struct {
	base, capKey, smsKey string
	http                 *http.Client
	notice               map[string]any
}

func (c *client) do(method, path, key string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, out, err
}

func (c *client) post(path, key string, body any) (int, error) {
	status, _, err := c.do("POST", path, key, body)
	return status, err
}

func (c *client) get(path, key string) (int, error) {
	status, _, err := c.do("GET", path, key, nil)
	return status, err
}

func (c *client) loadNotice() error {
	status, body, err := c.do("GET", "/v1/notices/onboarding?lang=en", c.capKey, nil)
	if err != nil || status != http.StatusOK {
		return fmt.Errorf("notice: status %d, error %v", status, err)
	}
	var n struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
		Hash    string `json:"hash"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return err
	}
	c.notice = map[string]any{"id": n.ID, "version": n.Version, "language": "en", "hash": n.Hash}
	return nil
}

// capture accepts purpose for a principal as a person on the app.
func (c *client) capture(principal, purpose string) (int, error) {
	return c.post("/v1/captures", c.capKey, map[string]any{
		"principal": principal, "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": c.notice, "choices": []map[string]any{{"purpose": purpose, "choice": "accept"}, {"purpose": "loan-underwriting", "choice": "accept"}},
	})
}

// seed creates principals SEED-<worker>-<n> until d has passed and returns how many it created.
func (c *client) seed(ctx context.Context, d time.Duration, n int) (int, result) {
	var created atomic.Int64
	deadline := time.Now().Add(d)
	var wg sync.WaitGroup
	lat := make([][]time.Duration, n)
	errs := make([]int, n)
	stopProgress := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopProgress:
				return
			case <-time.After(15 * time.Second):
				progress("seeded %d", created.Load())
			}
		}
	}()
	for w := range n {
		wg.Go(func() {
			for i := 1; time.Now().Before(deadline) && ctx.Err() == nil; i++ {
				start := time.Now()
				status, err := c.capture(fmt.Sprintf("S%d-%d", w, i), "loan-offers-sms")
				if err != nil || status != 201 {
					errs[w]++
					continue
				}
				lat[w] = append(lat[w], time.Since(start))
				created.Add(1)
			}
		})
	}
	wg.Wait()
	close(stopProgress)
	var all []time.Duration
	failed := 0
	for w := range n {
		all = append(all, lat[w]...)
		failed += errs[w]
	}
	return int(created.Load()), summarise("seed: capture, new principal, accept 2 purposes", n, all, failed, d)
}

// existing returns a function that names a random seeded principal. Seeding numbers each worker's principals from 1.
func (c *client) existing(total int) func() string {
	perWorker := make([]int, *workers)
	for i := range perWorker {
		perWorker[i] = total / *workers
	}
	return func() string {
		w := rand.IntN(*workers)
		return fmt.Sprintf("S%d-%d", w, 1+rand.IntN(max(1, perWorker[w]-1)))
	}
}

func (c *client) head() int64 {
	_, body, err := c.do("GET", "/v1/feed?limit=1&cursor=0", c.smsKey, nil)
	if err != nil {
		return 0
	}
	var f struct {
		Head int64 `json:"head"`
	}
	if json.Unmarshal(body, &f) != nil {
		return 0
	}
	return f.Head
}

// waitSequenced waits until the leader has sequenced everything queued, so feed reads see a settled head,
// and reports how fast the backlog drained.
func (c *client) waitSequenced(ctx context.Context, pool *pgxpool.Pool) error {
	queued := func() (n int64, err error) {
		err = pool.QueryRow(ctx, `SELECT count(*) FROM unsequenced`).Scan(&n)
		return n, err
	}
	start := time.Now()
	backlog, err := queued()
	if err != nil {
		return fmt.Errorf("feed backlog: %w", err)
	}
	progress("feed backlog %d events", backlog)
	for n, polls := backlog, 0; n > 0; polls++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
		if n, err = queued(); err != nil {
			return fmt.Errorf("feed backlog: %w", err)
		}
		if polls%5 == 4 {
			progress("feed backlog %d events", n)
		}
	}
	took := time.Since(start)
	progress("feed drained: %d events in %s, %.0f events/s while idle, head %d", backlog, took.Round(time.Second), float64(backlog)/took.Seconds(), c.head())
	return nil
}

// drive runs fn from clients goroutines for d and summarises the latencies of the 2xx responses.
func drive(ctx context.Context, name string, clients int, d time.Duration, fn func(string) (int, error)) result {
	var wg sync.WaitGroup
	lat := make([][]time.Duration, clients)
	errs := make([]int, clients)
	deadline := time.Now().Add(d)
	for w := range clients {
		wg.Go(func() {
			for time.Now().Before(deadline) && ctx.Err() == nil {
				start := time.Now()
				status, err := fn("")
				if err != nil || status/100 != 2 {
					errs[w]++
					continue
				}
				lat[w] = append(lat[w], time.Since(start))
			}
		})
	}
	wg.Wait()
	var all []time.Duration
	failed := 0
	for w := range clients {
		all = append(all, lat[w]...)
		failed += errs[w]
	}
	return summarise(name, clients, all, failed, d)
}

func summarise(name string, clients int, lat []time.Duration, failed int, d time.Duration) result {
	slices.Sort(lat)
	r := result{Name: name, Clients: clients, Requests: len(lat), Errors: failed, Duration: d}
	if len(lat) > 0 {
		r.P50, r.P99, r.Max = lat[len(lat)/2], lat[min(len(lat)-1, len(lat)*99/100)], lat[len(lat)-1]
	}
	return r
}

func report(results []result, seeded int, principals, events int64, size string) {
	fmt.Printf("Principals seeded through the API: %d\n", seeded)
	fmt.Printf("Rows after the run: %d principals, %d events, database %s\n\n", principals, events, size)
	fmt.Println("| Measurement | Clients | Requests | Errors | Per second | p50 | p99 | Max |")
	fmt.Println("|---|---|---|---|---|---|---|---|")
	for _, r := range results {
		fmt.Printf("| %s | %d | %d | %d | %.0f | %s | %s | %s |\n", r.Name, r.Clients, r.Requests, r.Errors,
			float64(r.Requests)/r.Duration.Seconds(), ms(r.P50), ms(r.P99), ms(r.Max))
	}
}

func ms(d time.Duration) string { return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond)) }

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func waitReady(ctx context.Context, base string) error {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(base + "/readyz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("server not ready on %s", base)
}
