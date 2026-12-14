package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/store"
)

const (
	defaultLimit = 100
	maxLimit     = 1000
)

// readBody reads the whole request body, which guard has already bounded.
func readBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(r.Body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, failure(http.StatusRequestEntityTooLarge, ProblemTooLarge, fmt.Sprintf("body exceeds %d bytes", tooLarge.Limit))
	}
	if err != nil {
		return nil, badRequest("body could not be read")
	}
	return body, nil
}

// decode parses body into v. Unknown members are refused so a misspelt field fails loudly;
// numbers stay json.Number so custom fields keep exact integers.
func decode(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return badRequest(jsonDetail(err))
	}
	if _, err := dec.Token(); err != io.EOF {
		return badRequest("request body is not valid JSON: unexpected data after the document")
	}
	return nil
}

// jsonDetail describes a decoding failure in terms of the document: JSON field names, never Go types.
func jsonDetail(err error) string {
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &typ) && typ.Field != "":
		return "field " + typ.Field + " has the wrong type"
	case errors.As(err, &typ):
		return "request body has the wrong type"
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return "unknown field " + strings.TrimPrefix(err.Error(), "json: unknown field ")
	}
	return "request body is not valid JSON"
}

// decodeBody reads and parses the request body into v.
func decodeBody(r *http.Request, v any) ([]byte, error) {
	body, err := readBody(r)
	if err != nil {
		return nil, err
	}
	return body, decode(body, v)
}

// principalParam is the {principal} path value.
func principalParam(r *http.Request) (string, error) {
	id := r.PathValue("principal")
	if !consent.ValidPrincipal(id) {
		return "", badRequest("principal is not [A-Za-z0-9._:@-]{1,128}")
	}
	return id, nil
}

// limitParam reads ?limit=, default 100, 1 to 1000.
func limitParam(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return defaultLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxLimit {
		return 0, badRequest("limit must be an integer from 1 to 1000")
	}
	return n, nil
}

// boolParam reads an optional boolean query parameter.
func boolParam(r *http.Request, name string) (*bool, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return nil, badRequest(name + " must be true or false")
	}
	return &b, nil
}

// timeParam reads an optional RFC 3339 query parameter.
func timeParam(r *http.Request, name string) (time.Time, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, badRequest(name + " must be an RFC 3339 time")
	}
	return t, nil
}

var isoDuration = regexp.MustCompile(`^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?)?$`)

// parseDuration reads an ISO 8601 duration of days, hours, minutes and seconds.
func parseDuration(s string) (time.Duration, error) {
	m := isoDuration.FindStringSubmatch(s)
	if m == nil || s == "P" || s[len(s)-1] == 'T' {
		return 0, fmt.Errorf("%q is not an ISO 8601 duration (PnDTnHnMnS)", s)
	}
	var d time.Duration
	for i, unit := range []time.Duration{24 * time.Hour, time.Hour, time.Minute, time.Second} {
		if m[i+1] == "" {
			continue
		}
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return 0, err
		}
		d += time.Duration(n) * unit
	}
	return d, nil
}

// idempotent runs do under the request's Idempotency-Key, if it has one. The first call with a
// key runs do with the in-flight row it owns; a repeat with the same body replays the stored
// response; the same key with another body is 422. do returns the status and response body. A failure
// abandons the key so a retry can run. When finish is set the response is stored here, for writes
// that do not commit it with their events. [design sections 7 and 22.20]
func (s *Server) idempotent(w http.ResponseWriter, r *http.Request, c engine.Caller, body []byte, finish bool,
	do func(idem *engine.Idem) (status int, resp any, err error)) error {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		status, resp, err := do(nil)
		if err != nil {
			return err
		}
		return writeJSON(w, status, resp)
	}
	if len(key) > 128 {
		return badRequest("Idempotency-Key is longer than 128 characters")
	}
	scope := "system:" + string(c.System)
	if c.Subject != "" {
		scope = "staff:" + c.Subject
	}
	sum := sha256.Sum256(append([]byte(r.Method+" "+r.URL.Path+"\n"), body...))
	st := s.Store
	stored, err := st.Begin(r.Context(), scope, key, sum[:])
	switch {
	case errors.Is(err, store.ErrConflict):
		return failure(http.StatusUnprocessableEntity, ProblemIdempotency, "this Idempotency-Key was used with a different request")
	case err != nil:
		return err
	case stored != nil:
		w.Header().Set("Idempotent-Replay", "true")
		writeBody(w, stored.Status, stored.Body)
		return nil
	}
	abandon := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := st.Abandon(ctx, scope, key); err != nil {
			s.log().WarnContext(ctx, "api.Server idempotency key abandon errored", "error", err)
		}
	}
	status, resp, err := do(&engine.Idem{Scope: scope, Key: key, RequestHash: sum[:]})
	if err != nil {
		abandon()
		return err
	}
	out, err := json.Marshal(resp)
	if err != nil {
		abandon()
		return err
	}
	if finish {
		if err := st.Finish(r.Context(), scope, key, store.Stored{Status: status, Body: out}); err != nil {
			abandon()
			return err
		}
	}
	writeBody(w, status, out)
	return nil
}

// optTime points at t, or is nil for the zero time so the member is omitted.
func optTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// decodeLoose parses body into v and ignores members v does not model. The evidence verifier
// uses it: unknown members are then absent from the re-canonicalised document and fail its
// signature check, instead of being refused as a malformed request. Numbers stay json.Number so
// custom integers canonicalise exactly.
func decodeLoose(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return badRequest(jsonDetail(err))
	}
	return nil
}
