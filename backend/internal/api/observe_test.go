package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/store"
)

// debugLogger logs everything to w the way the server does, with request ids from the context.
func debugLogger(w io.Writer) *slog.Logger {
	l, err := obs.NewLogger(w, obs.LogOptions{Level: "debug", Service: "consent", Version: "test"})
	if err != nil {
		panic(err)
	}
	return l
}

func TestValidRequestID(t *testing.T) {
	for id, want := range map[string]bool{
		"abc-123_X.y":           true,
		strings.Repeat("a", 64): true,
		strings.Repeat("a", 65): false,
		"":                      false,
		"has space":             false,
		"line\nbreak":           false,
		`quote"`:                false,
		"unicode-é":             false,
		"a/b":                   false,
	} {
		if got := validRequestID(id); got != want {
			t.Errorf("validRequestID(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestObserveRequestIDAndHeaders(t *testing.T) {
	e := newMemEnv(t)
	for _, tc := range []struct {
		name, inbound string
		keep          bool
	}{{"valid inbound id is kept", "gw-42.a", true}, {"invalid inbound id is replaced", "bad id\"", false}, {"absent id is generated", "", false}} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/healthz", nil)
			if tc.inbound != "" {
				req.Header.Set("X-Request-Id", tc.inbound)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			got := resp.Header.Get("X-Request-Id")
			if tc.keep && got != tc.inbound || !tc.keep && (got == tc.inbound || !validRequestID(got)) {
				t.Errorf("X-Request-Id = %q for inbound %q", got, tc.inbound)
			}
			if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("headers = %v", resp.Header)
			}
		})
	}
}

func TestObserveLogLevels(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{Log: debugLogger(&logs)}
	for _, tc := range []struct {
		status int
		level  string
	}{{200, "DEBUG"}, {302, "DEBUG"}, {404, "DEBUG"}, {401, "WARN"}, {429, "WARN"}, {500, "ERROR"}, {503, "ERROR"}} {
		logs.Reset()
		h := s.observe("/x", "test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
		if !strings.Contains(logs.String(), `"level":"`+tc.level+`"`) || !strings.Contains(logs.String(), `"msg":"api.Server request completed"`) {
			t.Errorf("status %d: %s", tc.status, logs.String())
		}
	}
}

func TestPanicBecomesProblem500(t *testing.T) {
	e := newMemEnv(t)
	var logs bytes.Buffer
	s := &Server{Log: debugLogger(&logs), Metrics: newTestMetrics(t, e.eng.Config, e.st)}
	h := s.observe("/x", "boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("kaboom") }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-Request-Id", "req-7")
	h.ServeHTTP(w, r) // must not panic

	if w.Code != 500 || w.Header().Get("Content-Type") != "application/problem+json" ||
		!strings.Contains(w.Body.String(), "urn:lattiq:consent:problem:internal") {
		t.Errorf("response = %d %s %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	for _, want := range []string{`"level":"ERROR"`, `"request_id":"req-7"`, `"panic":"kaboom"`, `"stack":"goroutine`, `"http.route":"/x"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %s: %s", want, logs.String())
		}
	}
	scrape := httptest.NewRecorder()
	s.Metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), `http_server_request_duration_seconds_count{error_type="500",http_request_method="GET",http_response_status_code="500",http_route="/x",network_protocol_version="1.1",url_scheme="http"} 1`) {
		t.Errorf("500 not counted:\n%s", scrape.Body)
	}
}

func TestPanicAfterWriteKeepsResponse(t *testing.T) {
	s := &Server{Log: debugLogger(io.Discard)}
	h := s.observe("/x", "boom", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("partial"))
		panic("late")
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	if w.Body.String() != "partial" {
		t.Errorf("body = %q", w.Body)
	}
}

func TestAbortHandlerIsRepanickedAndNotLogged(t *testing.T) {
	e := newMemEnv(t)
	var logs bytes.Buffer
	s := &Server{Log: debugLogger(&logs), Metrics: newTestMetrics(t, e.eng.Config, e.st)}
	h := s.observe("/x", "abort", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer func() {
		if p := recover(); p != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler", p)
		}
		if strings.Contains(logs.String(), "panicked") {
			t.Errorf("abort was logged as a panic: %s", logs.String())
		}
		scrape := httptest.NewRecorder()
		s.Metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if strings.Contains(scrape.Body.String(), `http_response_status_code="500"`) {
			t.Errorf("a deliberate abort was counted as a 500:\n%s", scrape.Body)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
}

func TestObserveContinuesTheTraceAndStampsLogs(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(prevTP); otel.SetTextMapPropagator(prevProp) })

	var logs bytes.Buffer
	s := &Server{Log: debugLogger(&logs)}
	h := s.observe("/v1/principals/{principal}/events", "listEvents", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	r := httptest.NewRequest(http.MethodPost, "/v1/principals/SECRET-PERSON-77/events", nil)
	const traceID = "0af7651916cd43dd8448eb211c80319c"
	r.Header.Set("Traceparent", "00-"+traceID+"-b7ad6b7169203331-01")
	h.ServeHTTP(httptest.NewRecorder(), r)

	spans := sr.Ended()
	if len(spans) != 1 || spans[0].SpanContext().TraceID().String() != traceID || spans[0].Name() != "POST /v1/principals/{principal}/events" || spans[0].Status().Code.String() != "Error" {
		t.Fatalf("spans = %+v", spans)
	}
	for _, a := range spans[0].Attributes() {
		if strings.Contains(a.Value.String(), "SECRET-PERSON") {
			t.Errorf("span attribute %s holds the path", a.Key)
		}
	}
	if !strings.Contains(logs.String(), `"trace_id":"`+traceID+`"`) {
		t.Errorf("access log lacks the trace id: %s", logs.String())
	}
}

func TestInvalidRequestListsEveryProblem(t *testing.T) {
	e := newMemEnv(t)
	body := map[string]any{"principals": []string{"bad id", "worse!"}, "purposes": []string{"loan-offers-sms"}}
	r := e.call("POST", "/v1/checks", e.key("sms-campaigns", auth.ScopeCheck), body)
	p := r.problem(t)
	if r.status != 422 || len(p.Errors) != 2 {
		t.Fatalf("%d %+v", r.status, p)
	}
	first, _ := p.Errors[0].(map[string]any)
	if first["field"] != "/principals/0" || first["code"] != "principal_invalid" || first["message"] == "" {
		t.Errorf("first error = %v", first)
	}
}

type poolStore struct{ store.Store }

func (poolStore) PoolStats() map[string]store.PoolStat {
	return map[string]store.PoolStat{
		"primary": {Acquired: 3, Idle: 2, Max: 10, CanceledAcquires: 7},
		"replica": {Max: 4},
	}
}

// newTestMetrics builds Metrics on a fresh telemetry setup with no export and an empty
// environment, so tests do not share instruments.
func newTestMetrics(t *testing.T, history *config.History, st store.Store) *Metrics {
	t.Helper()
	res, err := obs.NewResource(context.Background(), obs.ResourceOptions{Service: "consent", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	tel, err := obs.Setup(context.Background(), obs.Options{Resource: res, Getenv: func(string) string { return "" },
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })
	m, err := NewMetrics(tel, history, st)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func scrapeMetrics(t *testing.T, m *Metrics) string {
	t.Helper()
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return w.Body.String()
}

func TestMetricsExposePoolState(t *testing.T) {
	e := newMemEnv(t)
	body := scrapeMetrics(t, newTestMetrics(t, e.eng.Config, poolStore{e.st}))
	for _, want := range []string{
		`db_client_connection_count{db_client_connection_pool_name="primary",db_client_connection_state="used"} 3`,
		`db_client_connection_count{db_client_connection_pool_name="primary",db_client_connection_state="idle"} 2`,
		`db_client_connection_max{db_client_connection_pool_name="replica"} 4`,
		`db_client_connection_timeouts_total{db_client_connection_pool_name="primary"} 7`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s:\n%s", want, body)
		}
	}
}

func TestMetricsJobRunsAndLeader(t *testing.T) {
	e := newMemEnv(t)
	m := newTestMetrics(t, e.eng.Config, e.st)
	m.Leader(true)
	m.JobRun("sequence", 2*time.Millisecond, nil)
	m.JobRun("digest", time.Second, context.DeadlineExceeded)
	m.JobRun("expire", time.Second, errors.New("boom"))
	body := scrapeMetrics(t, m)
	for _, want := range []string{
		`consent_leader 1`,
		`consent_job_duration_seconds_count{consent_job_name="sequence"} 1`,
		`consent_job_duration_seconds_count{consent_job_name="digest",error_type="timeout"} 1`,
		`consent_job_duration_seconds_count{consent_job_name="expire",error_type="_OTHER"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s:\n%s", want, body)
		}
	}
}

// TestNoPrincipalInTelemetry drives real requests that carry a principal id in the path, the
// query and the body, and checks no metric label and no span attribute holds it.
func TestNoPrincipalInTelemetry(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prevTP) })

	e := newMemEnv(t)
	const who = "PRINCIPAL-SECRET-4242"
	e.capture(who, "loan-offers-sms", "accept")
	e.call("POST", "/v1/checks", e.key("sms-campaigns", auth.ScopeCheck), map[string]any{"principals": []string{who}, "purposes": []string{"loan-offers-sms"}})
	e.call("GET", "/v1/principals/"+who, e.key("sms-campaigns", auth.ScopeRead), nil)
	e.call("GET", "/v1/principals/"+who+"/events?limit=5", e.staff[auth.RoleAuditor], nil)
	e.call("GET", "/nowhere/"+who, "", nil)

	resp, err := http.Get(e.admin.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), who) {
		t.Errorf("a metric label holds the principal id")
	}
	if !strings.Contains(string(body), `http_route="/v1/principals/{principal}"`) {
		t.Errorf("route template missing from metrics:\n%s", body)
	}
	spans := sr.Ended()
	if len(spans) == 0 {
		t.Fatal("no spans recorded")
	}
	for _, s := range spans {
		if strings.Contains(s.Name(), who) {
			t.Errorf("span name %q holds the principal id", s.Name())
		}
		for _, a := range s.Attributes() {
			if strings.Contains(a.Value.String(), who) {
				t.Errorf("span %s attribute %s holds the principal id", s.Name(), a.Key)
			}
		}
	}
}
