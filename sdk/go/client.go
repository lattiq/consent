// Package consent is a client for the Consent Lifecycle Manager API and an
// offline verifier for its evidence exports. It uses only the standard library.
package consent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Version is the SDK version, sent in the User-Agent.
const Version = "1.0.0"

// Client calls one Consent Lifecycle Manager server. It is safe for concurrent use.
type Client struct {
	base      string
	token     string
	userAgent string
	http      *http.Client

	maxRetries int
	wait       func(ctx context.Context, d time.Duration) error // replaced in tests
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient replaces the default http.Client, for proxies, TLS settings or tracing.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithTimeout sets the per-request timeout. The default is 10 seconds.
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.http.Timeout = d } }

// WithUserAgent appends a product token to the User-Agent.
func WithUserAgent(s string) Option { return func(c *Client) { c.userAgent += " " + s } }

// WithMaxRetries sets how many times a request answered 429 is sent again after the server's
// Retry-After wait. The default is 2; 0 turns retrying off. A 429 is refused before the server
// does any work, so a retry is always safe. A wait longer than 30 seconds is not taken: the
// *Error is returned with RetryAfter set.
func WithMaxRetries(n int) Option { return func(c *Client) { c.maxRetries = max(n, 0) } }

// maxRetryWait is the longest Retry-After the client sleeps through.
const maxRetryWait = 30 * time.Second

// New returns a client for the server at baseURL (for example "https://consent.example.com").
// token is a system API key "ck_<id>_<secret>" or an OIDC bearer token; it is sent as a bearer credential.
// The /v1 prefix is added by the client.
func New(baseURL, token string, opts ...Option) *Client {
	c := &Client{
		base:      strings.TrimRight(baseURL, "/") + "/v1",
		token:     token,
		userAgent: "lattiq-consent-go/" + Version,
		http:      &http.Client{Timeout: 10 * time.Second},

		maxRetries: 2,
		wait:       sleep,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// do sends one request and decodes a JSON response into out (when non-nil).
// A non-2xx status becomes *Error. A body is sent as JSON.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, idemKey string, body, out any) error {
	raw, err := c.send(ctx, method, path, query, idemKey, body)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("consent: decode %s %s: %w", method, path, err)
	}
	return nil
}

// send sends the request and, on 429, waits Retry-After and sends it again, up to maxRetries times.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, idemKey string, body any) ([]byte, error) {
	for tries := 0; ; tries++ {
		raw, err := c.sendOnce(ctx, method, path, query, idemKey, body)
		var e *Error
		if !errors.As(err, &e) || e.Status != http.StatusTooManyRequests || tries >= c.maxRetries || e.RetryAfter > maxRetryWait {
			return raw, err
		}
		if err := c.wait(ctx, max(e.RetryAfter, time.Second)); err != nil {
			return nil, err
		}
	}
}

// sleep waits d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) sendOnce(ctx context.Context, method, path string, query url.Values, idemKey string, body any) ([]byte, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("consent: encode request: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, application/problem+json")
	req.Header.Set("User-Agent", c.userAgent)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		e := decodeError(resp.StatusCode, raw)
		e.RetryAfter = retryAfter(resp.Header.Get("Retry-After"))
		return nil, e
	}
	return raw, nil
}

// newIdempotencyKey returns a random key for Idempotency-Key.
func newIdempotencyKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func principalPath(p, suffix string) string {
	return "/principals/" + url.PathEscape(p) + suffix
}

// Capture records choices. A request without IdempotencyKey gets a generated one, so
// resending the same CaptureRequest value after a network failure is safe.
func (c *Client) Capture(ctx context.Context, req *CaptureRequest) (*CaptureResult, error) {
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = newIdempotencyKey()
	}
	var out CaptureResult
	if err := c.do(ctx, http.MethodPost, "/captures", nil, req.IdempotencyKey, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Check returns one result per principal per purpose, in request order.
// The server accepts up to 1000 principals and 50 purposes per call.
func (c *Client) Check(ctx context.Context, principals, purposes []string) ([]CheckResult, error) {
	var out struct {
		Results []CheckResult `json:"results"`
	}
	body := map[string]any{"principals": principals, "purposes": purposes}
	if err := c.do(ctx, http.MethodPost, "/checks", nil, "", body, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

// Artefact returns the signed current state of a principal.
func (c *Client) Artefact(ctx context.Context, principal string) (*Artefact, error) {
	var out Artefact
	if err := c.do(ctx, http.MethodGet, principalPath(principal, ""), nil, "", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// History iterates over a principal's events in chain order, following cursors.
// Iteration stops after the first error, which is yielded as the last pair.
func (c *Client) History(ctx context.Context, principal string) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		cursor := ""
		for {
			q := url.Values{}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			var page struct {
				Items      []Event `json:"items"`
				NextCursor *string `json:"next_cursor"`
			}
			if err := c.do(ctx, http.MethodGet, principalPath(principal, "/events"), q, "", nil, &page); err != nil {
				yield(Event{}, err)
				return
			}
			for _, ev := range page.Items {
				if !yield(ev, nil) {
					return
				}
			}
			if page.NextCursor == nil || *page.NextCursor == "" {
				return
			}
			cursor = *page.NextCursor
		}
	}
}

// NoticeSent records that the s.5(2) notice was sent to a principal.
func (c *Client) NoticeSent(ctx context.Context, principal string, req *NoticeSentRequest) (*NoticeSentResult, error) {
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = newIdempotencyKey()
	}
	var out NoticeSentResult
	if err := c.do(ctx, http.MethodPost, principalPath(principal, "/notice-sent"), nil, req.IdempotencyKey, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Notice fetches the current version of a notice in a language. Use NoticeVersion for an older one.
func (c *Client) Notice(ctx context.Context, id, lang string) (*Notice, error) {
	return c.NoticeVersion(ctx, id, lang, 0)
}

// NoticeVersion fetches a specific notice version; version 0 means the current one.
func (c *Client) NoticeVersion(ctx context.Context, id, lang string, version int) (*Notice, error) {
	q := url.Values{"lang": {lang}}
	if version > 0 {
		q.Set("version", strconv.Itoa(version))
	}
	var out Notice
	if err := c.do(ctx, http.MethodGet, "/notices/"+url.PathEscape(id), q, "", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Evidence returns the signed evidence export for a principal as the exact bytes the
// server sent. Store those bytes unchanged: Verify checks them byte for byte after
// canonicalisation. withChecks adds the check log.
func (c *Client) Evidence(ctx context.Context, principal string, withChecks bool) ([]byte, error) {
	q := url.Values{}
	if withChecks {
		q.Set("checks", "true")
	}
	return c.send(ctx, http.MethodGet, principalPath(principal, "/evidence"), q, "", nil)
}

// JWKS fetches the public signing keys, in the form Verify accepts.
func (c *Client) JWKS(ctx context.Context) ([]byte, error) {
	return c.send(ctx, http.MethodGet, "/jwks", nil, "", nil)
}
