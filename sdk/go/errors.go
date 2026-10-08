package consent

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const problemPrefix = "urn:lattiq:consent:problem:"

// Error is a non-2xx response from the server. The fields are those of the
// RFC 9457 problem document; Errors holds the per-item findings of a 409
// capture_refused or a 422.
type Error struct {
	Type     string           `json:"type"`
	Title    string           `json:"title"`
	Status   int              `json:"status"`
	Detail   string           `json:"detail,omitempty"`
	Instance string           `json:"instance,omitempty"`
	Errors   []map[string]any `json:"errors,omitempty"`

	// RetryAfter is the wait the server asked for in Retry-After, as on a 429 rate_limited.
	// Zero when the response had none.
	RetryAfter time.Duration `json:"-"`
}

// Code returns the problem slug, for example "capture_refused" or
// "idempotency_mismatch". It is empty when the server sent no recognised type.
func (e *Error) Code() string {
	return strings.TrimPrefix(e.Type, problemPrefix)
}

func (e *Error) Error() string {
	s := fmt.Sprintf("consent: %d %s", e.Status, e.Title)
	if c := e.Code(); c != "" && c != e.Type {
		s += " (" + c + ")"
	}
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

func decodeError(status int, body []byte) *Error {
	e := &Error{}
	if json.Unmarshal(body, e) != nil || e.Status == 0 {
		*e = Error{Status: status, Title: truncate(strings.TrimSpace(string(body)), 200)}
	}
	return e
}

// retryAfter reads a Retry-After header of whole seconds, the only form the server sends. It
// returns 0 for a missing or unreadable value.
func retryAfter(h string) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	return 0
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
