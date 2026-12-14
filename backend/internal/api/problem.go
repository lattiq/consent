package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/store"
)

// Problem is an RFC 9457 body. Type is "urn:lattiq:consent:problem:<slug>".
type Problem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Instance string `json:"instance,omitempty"`
	Errors   []any  `json:"errors,omitempty"`
}

// Problem slugs used by handlers. Engine codes (purpose_unknown, notice_unknown and the rest)
// are used as given.
const (
	ProblemCaptureRefused     = "capture_refused"
	ProblemConfigInvalid      = "config_invalid"
	ProblemVersionConflict    = "version_conflict"
	ProblemIdempotency        = "idempotency_mismatch"
	ProblemInProgress         = "in_progress"
	ProblemUnauthorized       = "unauthorized"
	ProblemForbidden          = "forbidden"
	ProblemNotFound           = "not_found"
	ProblemBadRequest         = "bad_request"
	ProblemTooLarge           = "payload_too_large"
	ProblemNotReady           = "config_not_published"
	ProblemStorageUnavailable = "storage_unavailable"
	ProblemIdentityProvider   = "identity_provider_unavailable"
	ProblemInternal           = "internal"
)

const problemPrefix = "urn:lattiq:consent:problem:"

func newProblem(status int, slug, detail string, errs ...any) Problem {
	title := strings.ToUpper(slug[:1]) + strings.ReplaceAll(slug[1:], "_", " ")
	return Problem{Type: problemPrefix + slug, Title: title, Status: status, Detail: detail, Errors: errs}
}

// writeProblem encodes p as application/problem+json with its status.
func writeProblem(w http.ResponseWriter, p Problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

// httpError is a failure the handler itself detected, with the problem to send.
type httpError struct{ Problem }

func (e *httpError) Error() string { return e.Type + ": " + e.Detail }

func failure(status int, slug, detail string, errs ...any) error {
	return &httpError{newProblem(status, slug, detail, errs...)}
}

func badRequest(detail string) error {
	return failure(http.StatusBadRequest, ProblemBadRequest, detail)
}

// fail maps err to its problem, logs what a client cannot fix, and writes the response.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		he  *httpError
		bad *engine.ErrBadRequest
		inv *engine.ErrInvalid
		ref *engine.ErrRefused
		lim *limited
		p   Problem
	)
	switch {
	case errors.As(err, &lim):
		w.Header().Set("Retry-After", retryAfter(lim.wait))
		p = newProblem(http.StatusTooManyRequests, ProblemRateLimited, "too many requests; retry after the time in Retry-After")
	case errors.As(err, &he):
		p = he.Problem
	case errors.Is(err, auth.ErrUnauthorized):
		w.Header().Set("WWW-Authenticate", `Bearer realm="consent"`)
		p = newProblem(http.StatusUnauthorized, ProblemUnauthorized, "missing or invalid credential")
	case errors.Is(err, engine.ErrForbidden):
		p = newProblem(http.StatusForbidden, ProblemForbidden, "the credential does not allow this operation")
	case errors.As(err, &bad):
		p = newProblem(http.StatusBadRequest, bad.Code, bad.Message)
	case errors.As(err, &inv):
		p = newProblem(http.StatusUnprocessableEntity, inv.Errors[0].Code, inv.Errors[0].Message, fieldErrors(inv)...)
	case errors.As(err, &ref):
		errs := make([]any, len(ref.Refusals))
		for i, f := range ref.Refusals {
			errs[i] = f
		}
		p = newProblem(http.StatusConflict, ProblemCaptureRefused, "", errs...)
	case errors.Is(err, store.ErrNotFound):
		p = newProblem(http.StatusNotFound, ProblemNotFound, "no such resource")
	case errors.Is(err, store.ErrConflict):
		p = newProblem(http.StatusConflict, ProblemVersionConflict, "previous_version is not the current version")
	case errors.Is(err, store.ErrInProgress):
		p = newProblem(http.StatusConflict, ProblemInProgress, "a request with this Idempotency-Key is still being processed")
	case errors.Is(err, engine.ErrNotReady):
		p = newProblem(http.StatusServiceUnavailable, ProblemNotReady, "no config version has been published")
	case errors.Is(err, auth.ErrIdentityProvider):
		s.log().WarnContext(r.Context(), "api.Server identity provider unavailable", "error", err)
		p = newProblem(http.StatusServiceUnavailable, ProblemIdentityProvider, "the identity provider is unavailable; retry")
	case storageDown(err):
		s.log().WarnContext(r.Context(), "api.Server storage unavailable", "error", err)
		p = newProblem(http.StatusServiceUnavailable, ProblemStorageUnavailable, "storage is unavailable; retry")
	default:
		s.log().ErrorContext(r.Context(), "api.Server request errored", "error", err)
		p = newProblem(http.StatusInternalServerError, ProblemInternal, "internal error")
	}
	writeProblem(w, p)
}

// fieldError is one entry of errors[] in a 422: a problem with one member of the request.
type fieldError struct {
	Field   string `json:"field,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// fieldErrors lists every problem inv found, so a client fixes them in one round trip. A lone
// problem with no field has no list.
func fieldErrors(inv *engine.ErrInvalid) []any {
	all := inv.Errors
	if len(all) == 1 && all[0].Field == "" {
		return nil
	}
	out := make([]any, len(all))
	for i, e := range all {
		out[i] = fieldError{Field: e.Field, Code: e.Code, Message: e.Message}
	}
	return out
}

// storageDown reports whether err is the database being unreachable or shutting down rather than a bug.
func storageDown(err error) bool {
	var (
		netErr net.Error
		pgErr  *pgconn.PgError
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &netErr):
		return true
	case errors.As(err, &pgErr) && len(pgErr.Code) >= 2:
		// Classes 08 connection, 53 resources, 57 operator intervention, 58 system error.
		switch pgErr.Code[:2] {
		case "08", "53", "57", "58":
			return true
		}
	}
	return false
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
