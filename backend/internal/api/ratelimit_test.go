package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/auth"
)

func TestLimiterBurstRefillAndEviction(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newLimiter(Limit{Rate: 2, Burst: 2})
	l.now = func() time.Time { return now }
	for i := range 2 {
		if ok, _ := l.allow("a"); !ok {
			t.Fatalf("request %d within the burst was refused", i)
		}
	}
	ok, wait := l.allow("a")
	if ok || wait <= 0 || wait > 500*time.Millisecond {
		t.Fatalf("third request: ok=%v wait=%v, want refused with a wait up to 500ms", ok, wait)
	}
	if ok, _ := l.allow("b"); !ok {
		t.Error("another key shares the bucket")
	}
	now = now.Add(500 * time.Millisecond)
	if ok, _ := l.allow("a"); !ok {
		t.Error("a token should have refilled after 500ms")
	}
	now = now.Add(time.Hour)
	l.allow("c")
	if len(l.buckets) != 1 {
		t.Errorf("%d buckets after an idle hour, want only c", len(l.buckets))
	}
}

func TestLimiterFailsOpen(t *testing.T) {
	var off *limiter
	if ok, _ := off.allow("x"); !ok {
		t.Error("nil limiter refused")
	}
	if newLimiter(Limit{}) != nil {
		t.Error("zero rate should build no limiter")
	}
	if ok, _ := newLimiter(Limit{Rate: 1, Burst: 1}).allow(""); !ok {
		t.Error("unknown client refused")
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "192.0.2.1:5555"
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.7")
	if got := (&limits{}).clientIP(r); got != "192.0.2.1" {
		t.Errorf("remote addr: %q", got)
	}
	if got := (&limits{header: "X-Forwarded-For"}).clientIP(r); got != "198.51.100.7" {
		t.Errorf("last forwarded address: %q", got)
	}
	r.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := (&limits{header: "X-Forwarded-For"}).clientIP(r); got != "192.0.2.1" {
		t.Errorf("garbage header: %q", got)
	}
}

func TestRetryAfter(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "1", 10 * time.Millisecond: "1", time.Second: "1", 1500 * time.Millisecond: "2"} {
		if got := retryAfter(d); got != want {
			t.Errorf("retryAfter(%v) = %s, want %s", d, got, want)
		}
	}
}

func rateServer(t *testing.T, e *env, lim RateLimits) *httptest.Server {
	t.Helper()
	s := &Server{Engine: e.eng, Store: e.st, Auth: &auth.Authenticator{Keys: e.st}, Log: debugLogger(io.Discard), RateLimits: lim}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/v1/checks", strings.NewReader(`{"principals":["A"],"purposes":["loan-offers-sms"]}`))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestRateLimitByIPRunsBeforeAuth(t *testing.T) {
	e := newMemEnv(t)
	ts := rateServer(t, e, RateLimits{IP: Limit{Rate: 0.1, Burst: 2}})
	for i := range 2 {
		if r := post(t, ts.URL, "wrong"); r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("guess %d: %d, want 401", i, r.StatusCode)
		}
	}
	r := post(t, ts.URL, "wrong")
	if r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" {
		t.Fatalf("third guess: %d Retry-After=%q, want 429 with Retry-After", r.StatusCode, r.Header.Get("Retry-After"))
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("content type %q", ct)
	}
	// Probes are not limited.
	if resp, err := http.Get(ts.URL + "/healthz"); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("healthz: %v %v", resp, err)
	}
}

func TestRateLimitByCaller(t *testing.T) {
	e := newMemEnv(t)
	ts := rateServer(t, e, RateLimits{Caller: Limit{Rate: 0.1, Burst: 1}})
	sms, other := e.key("sms-campaigns", auth.ScopeCheck), e.key("mobile-app", auth.ScopeCheck)
	if r := post(t, ts.URL, sms); r.StatusCode != http.StatusOK {
		t.Fatalf("first: %d", r.StatusCode)
	}
	if r := post(t, ts.URL, sms); r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second: %d, want 429", r.StatusCode)
	}
	if r := post(t, ts.URL, other); r.StatusCode != http.StatusOK {
		t.Fatalf("another system: %d, want its own bucket", r.StatusCode)
	}
}

func TestRateLimitOffByDefault(t *testing.T) {
	e := newMemEnv(t)
	ts := rateServer(t, e, RateLimits{})
	for range 20 {
		if r := post(t, ts.URL, "wrong"); r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status %d", r.StatusCode)
		}
	}
}
