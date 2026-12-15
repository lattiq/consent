// Package api serves api/openapi.yaml on net/http. Handlers decode, authorise, call the
// engine, encode. Errors are RFC 9457 problem+json. Writes honour Idempotency-Key.
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/store"
)

// Limits on one request.
const (
	// MaxBody bounds a request body; publishing a config and verifying an export take MaxLargeBody.
	MaxBody      int64 = 1 << 20
	MaxLargeBody int64 = 16 << 20
	// RequestTimeout bounds the work behind one request.
	RequestTimeout = 30 * time.Second
)

// Store is the part of the persistence layer the handlers read directly. Writes go through
// the engine. The server passes the full store.Store.
type Store interface {
	store.Principals
	store.Chains
	store.Checks
	store.Feed
	store.Keys
	store.Idempotency
	LatestStats(ctx context.Context) (*store.Stats, error)
	Ping(ctx context.Context) error
}

// Server wires routes. Use cases go through Engine, which holds the config history and the
// signer; Store serves the read endpoints and idempotency keys.
type Server struct {
	Engine  *engine.Engine
	Store   Store
	Auth    *auth.Authenticator
	Metrics *Metrics // nil disables metrics
	// RateLimits turn on the in-process limiter; the zero value is off.
	RateLimits RateLimits
	Log        *slog.Logger
	// Version is reported in the X-Consent-Version header of /healthz.
	Version string
	// Docs serves the API reference at /docs. /openapi.yaml is served either way.
	Docs bool

	lims     *limits
	limsOnce sync.Once
	draining atomic.Bool
}

// handler is one operation: it writes its success response, or returns the error to render.
type handler func(w http.ResponseWriter, r *http.Request, c engine.Caller) error

// access names who may call a route: any of the scopes or any of the roles.
type access struct{ scopes, roles []string }

var (
	allStaff     = []string{auth.RoleAdministrator, auth.RoleComplianceOwner, auth.RoleOperator, auth.RoleAuditor}
	complianceRO = []string{auth.RoleAdministrator, auth.RoleComplianceOwner, auth.RoleAuditor}
)

// Handler returns the API router with /v1, /healthz, /readyz, /openapi.yaml, /docs when Docs is
// set, and the catch-all 404 mounted.
func (s *Server) Handler() http.Handler {
	s.limsOnce.Do(func() { s.lims = newLimits(s.RateLimits) })
	mux := http.NewServeMux()
	for _, rt := range []struct {
		pattern, name string
		body          int64
		who           access
		h             handler
	}{
		{"POST /v1/captures", "capture", MaxBody, access{[]string{auth.ScopeCapture}, []string{auth.RoleAdministrator, auth.RoleOperator}}, s.capture},
		{"POST /v1/checks", "check", MaxBody, access{[]string{auth.ScopeCheck}, nil}, s.check},
		{"GET /v1/principals", "listPrincipals", MaxBody, access{nil, complianceRO}, s.listPrincipals},
		{"GET /v1/principals/{principal}", "getArtefact", MaxBody, access{[]string{auth.ScopeRead}, allStaff}, s.getArtefact},
		{"GET /v1/principals/{principal}/events", "listEvents", MaxBody, access{[]string{auth.ScopeRead}, complianceRO}, s.listEvents},
		{"GET /v1/principals/{principal}/checks", "listChecks", MaxBody, access{nil, complianceRO}, s.listChecks},
		{"POST /v1/principals/{principal}/notice-sent", "markNoticeSent", MaxBody,
			access{[]string{auth.ScopeCapture}, []string{auth.RoleAdministrator, auth.RoleComplianceOwner, auth.RoleOperator}}, s.markNoticeSent},
		{"GET /v1/principals/{principal}/evidence", "exportEvidence", MaxBody, access{nil, complianceRO}, s.exportEvidence},
		{"POST /v1/evidence/verify", "verifyEvidence", MaxLargeBody, access{nil, complianceRO}, s.verifyEvidence},
		{"GET /v1/feed", "readFeed", MaxBody, access{[]string{auth.ScopeFeed}, nil}, s.readFeed},
		{"POST /v1/feed/acks", "acknowledge", MaxBody, access{[]string{auth.ScopeFeed}, nil}, s.acknowledge},
		{"GET /v1/config/versions", "listConfigVersions", MaxBody, access{nil, complianceRO}, s.listConfigVersions},
		{"POST /v1/config/versions", "publishConfig", MaxLargeBody, access{nil, []string{auth.RoleAdministrator, auth.RoleComplianceOwner}}, s.publishConfig},
		{"GET /v1/config/versions/{version}", "getConfigVersion", MaxBody, access{[]string{auth.ScopeRead}, complianceRO}, s.getConfigVersion},
		{"GET /v1/notices/{notice}", "renderNotice", MaxBody, access{[]string{auth.ScopeRead, auth.ScopeCapture}, allStaff}, s.renderNotice},
		{"GET /v1/stats", "getStats", MaxBody, access{nil, complianceRO}, s.getStats},
		{"GET /v1/systems", "listSystems", MaxBody, access{nil, complianceRO}, s.listSystems},
	} {
		mux.Handle(rt.pattern, s.observe(routeOf(rt.pattern), rt.name, s.guard(rt.who, rt.body, rt.h)))
	}
	mux.Handle("GET /v1/jwks", s.observe("/v1/jwks", "getJWKS", http.HandlerFunc(s.getJWKS)))
	mux.Handle("GET /healthz", s.observe("/healthz", "health", http.HandlerFunc(s.health)))
	mux.Handle("GET /readyz", s.observe("/readyz", "ready", http.HandlerFunc(s.ready)))
	mux.Handle("GET /openapi.yaml", s.observe("/openapi.yaml", "getOpenAPI", http.HandlerFunc(s.spec)))
	if s.Docs {
		mux.Handle("GET /docs", s.observe("/docs", "docs", http.HandlerFunc(s.docsPage)))
		// The page links its files relative to /docs, so /docs/ redirects there.
		mux.Handle("GET /docs/{$}", http.RedirectHandler("/docs", http.StatusMovedPermanently))
		mux.Handle("GET /docs/app.js", s.observe("/docs/app.js", "docsScript", http.HandlerFunc(s.docsScript)))
	}
	mux.Handle("/", s.observe("", "unmatched", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, newProblem(http.StatusNotFound, ProblemNotFound, "no such route"))
	})))
	return mux
}

// AdminHandler returns the router for the admin listener (--metrics-addr): /metrics only.
// Metrics are never mounted on the API listener. [design section 18]
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	if s.Metrics != nil {
		mux.Handle("GET /metrics", s.Metrics.Handler())
	}
	return mux
}

// guard authorises the caller, bounds the body and the work, and renders the handler's error.
func (s *Server) guard(who access, body int64, h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), RequestTimeout)
		defer cancel()
		r = r.WithContext(ctx)
		if s.lims != nil {
			if ok, wait := s.lims.ip.allow(s.lims.clientIP(r)); !ok {
				s.fail(w, r, &limited{wait})
				return
			}
		}
		c, err := s.Auth.Authorize(ctx, r, who.scopes, who.roles)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if s.lims != nil {
			key := "staff:" + c.Subject
			if c.System != "" {
				key = "system:" + string(c.System)
			}
			if ok, wait := s.lims.caller.allow(key); !ok {
				s.fail(w, r, &limited{wait})
				return
			}
		}
		if info := infoOf(ctx); info != nil {
			info.system, info.subject = string(c.System), c.Subject
		}
		r.Body = http.MaxBytesReader(w, r.Body, body)
		if err := h(w, r, c); err != nil {
			s.fail(w, r, err)
		}
	})
}

// reqInfo is what the access log and metrics learn about a request after routing.
type reqInfo struct{ system, subject string }

type ctxKey struct{}

func infoOf(ctx context.Context) *reqInfo {
	info, _ := ctx.Value(ctxKey{}).(*reqInfo)
	return info
}

// maxRequestIDLen bounds an inbound X-Request-Id.
const maxRequestIDLen = 64

// validRequestID reports whether a gateway's id is safe to log and echo: 1 to 64 characters
// from [A-Za-z0-9._-], so it cannot inject log lines or header splits.
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// routeOf returns the path template of a ServeMux pattern: "GET /v1/principals/{principal}"
// gives "/v1/principals/{principal}". It is the http.route of spans, metrics and logs.
func routeOf(pattern string) string {
	if _, path, ok := strings.Cut(pattern, " "); ok {
		return path
	}
	return pattern
}

// observe assigns the request id (a valid inbound X-Request-Id wins), sets the API response
// headers, turns a handler panic into a problem+json 500, records the server span and the HTTP
// metrics and writes one access log line: Debug for 2xx and 3xx, Warn for 4xx other than 404,
// Error for 5xx. route is the path template ("" when no route matched) and operation the
// OpenAPI operation id; the raw URL, which holds principal ids, is never recorded.
func (s *Server) observe(route, operation string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &reqInfo{}
		id := r.Header.Get("X-Request-Id")
		if !validRequestID(id) {
			id = newRequestID()
		}
		h := w.Header()
		h.Set("X-Request-Id", id)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		ctx, sr := s.Metrics.httpServer().Begin(r, route, operation)
		ctx = obs.WithRequestID(context.WithValue(ctx, ctxKey{}, info), id)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			p := recover()
			if p != nil {
				s.panicked(ctx, rec, route, operation, p)
			}
			sr.End(ctx, rec.status)
			s.accessLog(ctx, r, rec.status, route, operation, time.Since(start), info)
			if p == http.ErrAbortHandler {
				panic(p) // the server's own signal to drop the connection quietly
			}
		}()
		next.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// panicked answers a recovered handler panic with a 500 problem, if nothing was sent yet.
// http.ErrAbortHandler is deliberate: it is neither logged as an error nor counted as a 500, and
// the caller re-raises it.
func (s *Server) panicked(ctx context.Context, rec *statusRecorder, route, operation string, p any) {
	if p != http.ErrAbortHandler {
		rec.status = http.StatusInternalServerError
		s.log().ErrorContext(ctx, "api.Server handler panicked", "http.route", route, "consent.operation", operation,
			"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		if !rec.wrote {
			writeProblem(rec, newProblem(http.StatusInternalServerError, ProblemInternal, "internal error"))
		}
	}
}

// accessLog writes the request line with the OpenTelemetry HTTP attribute names. It names the
// calling system or staff subject, never a principal id.
func (s *Server) accessLog(ctx context.Context, r *http.Request, status int, route, operation string, took time.Duration, info *reqInfo) {
	attrs := []slog.Attr{slog.String("http.request.method", r.Method)}
	if route != "" {
		attrs = append(attrs, slog.String("http.route", route))
	}
	attrs = append(attrs, slog.Int("http.response.status_code", status), slog.String("consent.operation", operation))
	switch {
	case info.system != "":
		attrs = append(attrs, slog.String("consent.system", info.system))
	case info.subject != "":
		attrs = append(attrs, slog.String("user.id", info.subject))
	}
	attrs = append(attrs, slog.Float64("http.server.request.duration", took.Seconds()))
	level := slog.LevelDebug
	switch {
	case status >= 500:
		level = slog.LevelError
	case status >= 400 && status != http.StatusNotFound:
		level = slog.LevelWarn
	}
	s.log().LogAttrs(ctx, level, "api.Server request completed", attrs...)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// writeJSON sends v with status. Encoding failures after the header cannot be reported to the client.
func writeJSON(w http.ResponseWriter, status int, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	writeBody(w, status, body)
	return nil
}

func writeBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}
