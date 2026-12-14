package api

import (
	"bytes"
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
		h := s.observe("test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
		if !strings.Contains(logs.String(), `"level":"`+tc.level+`"`) || !strings.Contains(logs.String(), `"msg":"api.Server request completed"`) {
			t.Errorf("status %d: %s", tc.status, logs.String())
		}
	}
}

func TestPanicBecomesProblem500(t *testing.T) {
	e := newMemEnv(t)
	var logs bytes.Buffer
	s := &Server{Log: debugLogger(&logs), Metrics: NewMetrics(e.eng.Config, e.st)}
	h := s.observe("boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("kaboom") }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-Request-Id", "req-7")
	h.ServeHTTP(w, r) // must not panic

	if w.Code != 500 || w.Header().Get("Content-Type") != "application/problem+json" ||
		!strings.Contains(w.Body.String(), "urn:lattiq:consent:problem:internal") {
		t.Errorf("response = %d %s %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	for _, want := range []string{`"level":"ERROR"`, `"request_id":"req-7"`, `"panic":"kaboom"`, `"stack":"goroutine`, `"route":"boom"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %s: %s", want, logs.String())
		}
	}
	scrape := httptest.NewRecorder()
	s.Metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), `consent_http_requests_total{route="boom",status="500"} 1`) {
		t.Errorf("500 not counted:\n%s", scrape.Body)
	}
}

func TestPanicAfterWriteKeepsResponse(t *testing.T) {
	s := &Server{Log: debugLogger(io.Discard)}
	h := s.observe("boom", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	s := &Server{Log: debugLogger(&logs), Metrics: NewMetrics(e.eng.Config, e.st)}
	h := s.observe("abort", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer func() {
		if p := recover(); p != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler", p)
		}
		if strings.Contains(logs.String(), "panicked") {
			t.Errorf("abort was logged as a panic: %s", logs.String())
		}
		scrape := httptest.NewRecorder()
		s.Metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if strings.Contains(scrape.Body.String(), `route="abort",status="500"`) {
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
	h := s.observe("check", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	r := httptest.NewRequest(http.MethodPost, "/v1/principals/SECRET-PERSON-77/events", nil)
	const traceID = "0af7651916cd43dd8448eb211c80319c"
	r.Header.Set("Traceparent", "00-"+traceID+"-b7ad6b7169203331-01")
	h.ServeHTTP(httptest.NewRecorder(), r)

	spans := sr.Ended()
	if len(spans) != 1 || spans[0].SpanContext().TraceID().String() != traceID || spans[0].Name() != "api.check" || spans[0].Status().Code.String() != "Error" {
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
		"primary": {Acquired: 3, Idle: 2, Max: 10, EmptyAcquires: 7, AcquireWait: 1500 * time.Millisecond},
		"replica": {Max: 4},
	}
}

func TestMetricsExposePoolState(t *testing.T) {
	e := newMemEnv(t)
	m := NewMetrics(e.eng.Config, poolStore{e.st})
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{
		`consent_db_pool_connections{pool="primary",state="acquired"} 3`,
		`consent_db_pool_connections{pool="primary",state="idle"} 2`,
		`consent_db_pool_max_connections{pool="replica"} 4`,
		`consent_db_pool_empty_acquires_total{pool="primary"} 7`,
		`consent_db_pool_acquire_wait_seconds_total{pool="primary"} 1.5`,
	} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}
