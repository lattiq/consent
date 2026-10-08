package consent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const eventJSON = `{"id":"019254f0-1a2b-7c3d-8e4f-0a1b2c3d4e5f","type":"withdrawn","at":"2026-10-08T10:15:00+05:30","principal":"CUST-0099120","n":3,"prev":"sha256:0e1d2c3b4a5f6e7d8c9b0a1f2e3d4c5b6a7f8e9d0c1b2a3f4e5d6c7b8a9f0e1d","config_version":7,"system":"mobile-app","purpose":"loan-offers-sms","purpose_version":3,"choice":"decline","channel":"app","method":"screen","actor":{"type":"principal"},"child_or_ward":false,"preselected":false,"stale_notice":false}`

const artefactJSON = `{"schema":"consent-artefact/1","fiduciary":{"id":"acme-lending","name":"Acme Lending Pvt Ltd"},"principal":"CUST-0042871","child_or_ward":false,"as_of":"2026-10-08T10:15:00+05:30","chain":{"n":4,"head":"sha256:3d1e9b7c5a2f8e6d4c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b2a1f0e9d"},"config_version":7,"purposes":{"loan-offers-sms":{"label":"SMS","state":"active","valid":true,"basis":"consent","until":"2027-09-01T09:00:00+05:30","legal_basis":"consent","purpose_version":3}},"signature":"h..s"}`

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(srv.URL, "ck_x_y", WithUserAgent("test"))
}

func reply(w http.ResponseWriter, status int, body string) {
	if status >= 400 {
		w.Header().Set("Content-Type", "application/problem+json")
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func TestCaptureSendsKeyAndHeaders(t *testing.T) {
	var gotKey, gotAuth, gotUA string
	var gotBody map[string]any
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotAuth, gotUA = r.Header.Get("Idempotency-Key"), r.Header.Get("Authorization"), r.Header.Get("User-Agent")
		if r.URL.Path != "/v1/captures" || r.Method != http.MethodPost {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Error(err)
		}
		reply(w, 201, `{"events":[`+eventJSON+`],"artefact":`+artefactJSON+`}`)
	})
	req := &CaptureRequest{
		Principal: "CUST-0099120", Actor: Actor{Type: "principal"}, Channel: "app", Method: "screen",
		Choices: []Choice{{Purpose: "loan-offers-sms", Choice: "decline"}},
	}
	res, err := c.Capture(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if gotKey == "" || gotKey != req.IdempotencyKey {
		t.Errorf("idempotency key %q, request %q", gotKey, req.IdempotencyKey)
	}
	if gotAuth != "Bearer ck_x_y" || !strings.HasPrefix(gotUA, "lattiq-consent-go/") || !strings.HasSuffix(gotUA, " test") {
		t.Errorf("auth %q ua %q", gotAuth, gotUA)
	}
	if _, ok := gotBody["idempotency_key"]; ok {
		t.Error("idempotency key leaked into the body")
	}
	if res.Events[0].Type != "withdrawn" || res.Events[0].N != 3 || res.Artefact.Chain.N != 4 || !res.Artefact.Purposes["loan-offers-sms"].Valid {
		t.Errorf("decoded %+v", res)
	}
}

func TestCaptureRefusedError(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, 409, `{"type":"urn:lattiq:consent:problem:capture_refused","title":"Capture refused","status":409,"errors":[{"purpose":"partner-cross-sell","code":"reask_too_soon","reask_after":"2026-12-01T00:00:00+05:30"}]}`)
	})
	_, err := c.Capture(context.Background(), &CaptureRequest{Principal: "p"})
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v", err)
	}
	if e.Status != 409 || e.Code() != "capture_refused" || e.Errors[0]["code"] != "reask_too_soon" {
		t.Errorf("%+v", e)
	}
}

func TestNonProblemErrorBody(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { reply(w, 502, "bad gateway") })
	_, err := c.Artefact(context.Background(), "p")
	var e *Error
	if !errors.As(err, &e) || e.Status != 502 || e.Title != "bad gateway" {
		t.Fatalf("got %#v", err)
	}
}

func TestCheck(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Principals, Purposes []string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Error(err)
		}
		if len(b.Principals) != 2 || b.Purposes[0] != "loan-offers-sms" {
			t.Errorf("body %+v", b)
		}
		reply(w, 200, `{"results":[{"principal":"CUST-0042871","purpose":"loan-offers-sms","valid":true,"basis":"consent","until":"2027-09-01T09:00:00+05:30"},{"principal":"CUST-0099120","purpose":"loan-offers-sms","valid":false,"reason":"withdrawn"}]}`)
	})
	res, err := c.Check(context.Background(), []string{"CUST-0042871", "CUST-0099120"}, []string{"loan-offers-sms"})
	if err != nil {
		t.Fatal(err)
	}
	if !res[0].Valid || res[0].Until == nil || res[1].Valid || res[1].Reason != "withdrawn" {
		t.Errorf("%+v", res)
	}
}

func TestHistoryFollowsCursors(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/v1/principals/a%2Fb/events" {
			t.Errorf("path %s", r.URL.EscapedPath())
		}
		if r.URL.Query().Get("cursor") == "" {
			reply(w, 200, `{"items":[`+eventJSON+`],"next_cursor":"c2"}`)
			return
		}
		reply(w, 200, `{"items":[`+eventJSON+`],"next_cursor":null}`)
	})
	n := 0
	for ev, err := range c.History(context.Background(), "a/b") {
		if err != nil || ev.ID == "" {
			t.Fatal(err)
		}
		n++
	}
	if n != 2 {
		t.Errorf("got %d events", n)
	}
}

func TestNoticeAndNoticeSent(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/notices/onboarding":
			if r.URL.Query().Get("lang") != "hi" || r.URL.Query().Has("version") {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			reply(w, 200, `{"id":"onboarding","version":5,"language":"hi","languages":["en","hi"],"hash":"sha256:9f","text":"t\n","display_placeholders":[],"purposes":[{"id":"loan-offers-sms","version":3,"mandatory":false,"legal_basis":"consent","label":"l","description":"d","data_items":["x"]}],"links":{"withdraw":"https://a"},"policy":{"preselect_optional":false,"explicit_accept_mandatory":true},"current":true}`)
		case "/v1/principals/CUST-1/notice-sent":
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("no idempotency key")
			}
			reply(w, 201, `{"event":`+eventJSON+`,"cleared":["loan-offers-sms"]}`)
		default:
			t.Errorf("path %s", r.URL.Path)
		}
	})
	n, err := c.Notice(context.Background(), "onboarding", "hi")
	if err != nil || n.Version != 5 || !n.Current || n.Policy.ExplicitAcceptMandatory != true || n.Purposes[0].DataItems[0] != "x" {
		t.Fatalf("%+v %v", n, err)
	}
	s, err := c.NoticeSent(context.Background(), "CUST-1", &NoticeSentRequest{Channel: "sms", Actor: Actor{Type: "operator", ID: "OP-117"}})
	if err != nil || s.Cleared[0] != "loan-offers-sms" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestFollowAcksAfterHandlerSucceeds(t *testing.T) {
	var reads, acked atomic.Int32
	var ackedIDs []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/feed":
			reads.Add(1)
			if r.URL.Query().Get("cursor") == "0" {
				reply(w, 200, `{"items":[{"seq":90412,"ack_required":true,"event":`+eventJSON+`},{"seq":90413,"ack_required":false,"event":`+eventJSON+`}],"next_cursor":90413,"head":90413}`)
				return
			}
			reply(w, 200, `{"items":[],"next_cursor":90413,"head":90413}`)
		case "/v1/feed/acks":
			var b struct{ Events []string }
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Error(err)
			}
			ackedIDs = b.Events
			acked.Add(1)
			reply(w, 200, `{"acknowledged":1,"rejected":[]}`)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen []int64
	var saved []int64
	err := c.Follow(ctx, 0, func(e FeedEntry) error {
		seen = append(seen, e.Seq)
		return nil
	}, WithPollInterval(5*time.Millisecond), WithCursorSaved(func(cur int64) error {
		saved = append(saved, cur)
		if len(saved) == 2 {
			cancel()
		}
		return nil
	}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if len(seen) != 2 || acked.Load() != 1 || len(ackedIDs) != 1 || saved[0] != 90413 {
		t.Errorf("seen %v acks %d %v saved %v", seen, acked.Load(), ackedIDs, saved)
	}
}

func TestFollowHandlerFailureStopsWithoutAckingIt(t *testing.T) {
	var acked atomic.Int32
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/feed/acks" {
			acked.Add(1)
			reply(w, 200, `{"acknowledged":1,"rejected":[]}`)
			return
		}
		reply(w, 200, `{"items":[{"seq":1,"ack_required":true,"event":`+eventJSON+`}],"next_cursor":1,"head":1}`)
	})
	boom := errors.New("boom")
	err := c.Follow(context.Background(), 0, func(FeedEntry) error { return boom })
	if !errors.Is(err, boom) || acked.Load() != 0 {
		t.Errorf("err %v acks %d", err, acked.Load())
	}
}

func TestEvidenceReturnsBytes(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("checks") != "true" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		reply(w, 200, `{"a": 1}`)
	})
	b, err := c.Evidence(context.Background(), "CUST-1", true)
	if err != nil || string(b) != `{"a": 1}` {
		t.Fatalf("%q %v", b, err)
	}
}

func TestFeedIteratesPagesAndExposesTheCursor(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "0" {
			reply(w, 200, `{"items":[{"seq":1,"ack_required":false,"event":`+eventJSON+`}],"next_cursor":1,"head":3}`)
			return
		}
		reply(w, 200, `{"items":[{"seq":3,"ack_required":true,"event":`+eventJSON+`}],"next_cursor":3,"head":3}`)
	})
	page, err := c.ReadFeed(context.Background(), 0, 1)
	if err != nil || page.NextCursor != 1 || page.Head != 3 {
		t.Fatalf("%+v %v", page, err)
	}
	feed := c.Feed(0, 1)
	var seqs []int64
	for e, err := range feed.Entries(context.Background()) {
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, e.Seq)
	}
	if len(seqs) != 2 || seqs[0] != 1 || seqs[1] != 3 || feed.Cursor() != 3 {
		t.Errorf("entries %v, cursor %d", seqs, feed.Cursor())
	}
}

func TestRetriesOn429AfterRetryAfter(t *testing.T) {
	var calls atomic.Int32
	var waits []time.Duration
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.Header().Set("Retry-After", "7")
			reply(w, 429, `{"type":"urn:lattiq:consent:problem:rate_limited","title":"Rate limited","status":429}`)
			return
		}
		reply(w, 200, `{"results":[]}`)
	})
	c.wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	if _, err := c.Check(context.Background(), []string{"A"}, []string{"loan-offers-sms"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(waits) != 2 || waits[0] != 7*time.Second {
		t.Errorf("calls=%d waits=%v, want 3 calls and two 7s waits", calls.Load(), waits)
	}
}

func TestGivesUpOn429(t *testing.T) {
	for name, tc := range map[string]struct {
		opts       []Option
		retryAfter string
		wantCalls  int32
	}{
		"retries exhausted":      {nil, "1", 3},
		"retrying off":           {[]Option{WithMaxRetries(0)}, "1", 1},
		"wait longer than a cap": {nil, "120", 1},
		"no header waits 1s":     {[]Option{WithMaxRetries(1)}, "", 2},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			var waited time.Duration
			c := serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				reply(w, 429, `{"type":"urn:lattiq:consent:problem:rate_limited","title":"Rate limited","status":429}`)
			})
			for _, o := range tc.opts {
				o(c)
			}
			c.wait = func(_ context.Context, d time.Duration) error { waited = d; return nil }
			_, err := c.Check(context.Background(), []string{"A"}, []string{"p"})
			var e *Error
			if !errors.As(err, &e) || e.Status != 429 || e.Code() != "rate_limited" {
				t.Fatalf("err = %v", err)
			}
			if calls.Load() != tc.wantCalls {
				t.Errorf("calls = %d, want %d", calls.Load(), tc.wantCalls)
			}
			if tc.retryAfter == "120" && e.RetryAfter != 120*time.Second {
				t.Errorf("RetryAfter = %v", e.RetryAfter)
			}
			if tc.retryAfter == "" && waited != time.Second {
				t.Errorf("waited %v, want 1s", waited)
			}
		})
	}
}

func TestRetryStopsWhenContextEnds(t *testing.T) {
	var calls atomic.Int32
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "5")
		reply(w, 429, `{"type":"urn:lattiq:consent:problem:rate_limited","title":"x","status":429}`)
	})
	ctx, cancel := context.WithCancel(context.Background())
	c.wait = func(ctx context.Context, _ time.Duration) error { cancel(); return sleep(ctx, time.Hour) }
	if _, err := c.Check(ctx, []string{"A"}, []string{"p"}); !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Errorf("err = %v, calls = %d", err, calls.Load())
	}
}

func TestOtherErrorsAreNotRetried(t *testing.T) {
	var calls atomic.Int32
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "1")
		reply(w, 503, `{"type":"urn:lattiq:consent:problem:storage_unavailable","title":"x","status":503}`)
	})
	if _, err := c.Check(context.Background(), []string{"A"}, []string{"p"}); err == nil || calls.Load() != 1 {
		t.Errorf("err = %v, calls = %d", err, calls.Load())
	}
}
