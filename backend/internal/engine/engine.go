// Package engine implements the use cases over Store and config.History:
// capture, check, artefact, history, feed filtering, notice-sent marking.
// Handlers translate HTTP to these calls and back; jobs call the same
// primitives for expiry, grace, reminders and the checks digest.
package engine

import (
	"errors"
	"fmt"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/notice"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
)

// Store is the part of the persistence layer the engine uses. The server passes the full
// store.Store; tests can pass a fake that implements only these.
type Store interface {
	store.Principals
	store.Chains
	store.Checks
	store.Feed
}

// Engine is stateless apart from its dependencies; one per process.
type Engine struct {
	Store  Store
	Config *config.History
	Signer sign.Signer
	Now    func() time.Time
	// Labels are content/labels.yaml, used by Publish for the R.3 mandatory-label check on posted
	// bundles; nil skips that one check. The server loads them once at start.
	Labels map[consent.Language]notice.Labels
}

// ErrNotReady is returned while no config version has been published.
var ErrNotReady = errors.New("engine: no config version published")

// now truncates to the microsecond, the precision the store keeps. Anything finer would be
// hashed into an event and lost on the way back, so the chain would not verify. Linux clocks
// reach nanoseconds; macOS clocks stop at microseconds.
func (e *Engine) now() time.Time {
	t := time.Now()
	if e.Now != nil {
		t = e.Now()
	}
	return t.Truncate(time.Microsecond)
}

// current returns the config version in force.
func (e *Engine) current() (*config.Version, error) {
	cur := e.Config.Current()
	if cur == nil {
		return nil, ErrNotReady
	}
	return cur, nil
}

// Caller is the authenticated identity behind a request.
type Caller struct {
	System  consent.ID // set for API keys
	Subject string     // set for staff
	Roles   []string
	Scopes  []string
}

// system is the id written to events: the key's system, or the install itself for staff.
func (c Caller) system() string {
	if c.System != "" {
		return string(c.System)
	}
	return consent.JobSystem
}

// Idem identifies the in-flight idempotency row the handler's Begin created for this request;
// nil when the request sent no Idempotency-Key. The engine puts the finished row (status and the
// encoded response body) into the WriteSet so Append commits it with the events. [design section 7]
type Idem struct {
	Scope       string
	Key         string
	RequestHash []byte
}

func (i *Idem) finish(status int, body []byte) *store.IdempotencyFinish {
	if i == nil {
		return nil
	}
	return &store.IdempotencyFinish{Scope: i.Scope, Key: i.Key, RequestHash: i.RequestHash, Status: status, Body: body}
}

// Capture is the request body of POST /captures. [CAP-1 to CAP-7]
type Capture struct {
	Principal   string
	ChildOrWard *bool
	Actor       consent.Actor
	RecordedBy  *consent.RecordedBy // staff token: must equal the subject; system key: supplied by the branch app
	Channel     consent.Channel
	Method      consent.Method
	Notice      *consent.NoticeRef
	Choices     []ChoiceReq
	Import      *consent.Import
	Custom      consent.Custom
	Idem        *Idem
}

// ChoiceReq is one purpose choice.
type ChoiceReq struct {
	Purpose     consent.ID
	Choice      consent.Choice
	Preselected bool
}

// Refusal codes, in the order the capture rules apply. [design section 7]
const (
	RefuseGuardianRequired       = "guardian_required" // request-level: principal actor on a child, or guardian without child_or_ward true
	RefusePreselectionNotAllowed = "preselection_not_allowed"
	RefusePurposeRetired         = "purpose_retired"
	RefuseChildBarred            = "child_barred"
	RefuseReaskTooSoon           = "reask_too_soon"
	RefuseNoticeNotCurrent       = "notice_not_current"
)

// Refusal is one refused choice in a 409. Purpose is empty for request-level refusals.
type Refusal struct {
	Purpose    consent.ID `json:"purpose,omitempty"`
	Code       string     `json:"code"`
	ReaskAfter time.Time  `json:"reask_after,omitzero"`
}

// ErrRefused wraps refusals; the handler renders them as a problem.
type ErrRefused struct{ Refusals []Refusal }

func (e *ErrRefused) Error() string { return "capture refused" }

// Invalid codes for a 422.
const (
	InvalidNoticeUnknown         = "notice_unknown"
	InvalidNoticeHashMismatch    = "notice_hash_mismatch"
	InvalidNoticePurposeMismatch = "notice_purpose_mismatch"
	InvalidPurposeUnknown        = "purpose_unknown"
	InvalidChannelUnknown        = "channel_unknown"
	InvalidCustomValueType       = "custom_value_type"
	InvalidRecordedByMismatch    = "recorded_by_mismatch"

	// Shape codes the handler may also raise before calling the engine.
	InvalidPrincipal         = "principal_invalid"   // not [A-Za-z0-9._:@-]{1,128}
	InvalidActor             = "actor_invalid"       // unknown type, or guardian or operator without id
	InvalidMethod            = "method_invalid"      // not screen, read_aloud, api or import; import iff the capture carries import
	InvalidChoice            = "choice_invalid"      // no choices, a choice that is not accept or decline, or a purpose twice
	InvalidNoticeRequired    = "notice_required"     // accept without a notice and without import
	InvalidPurposeNotConsent = "purpose_not_consent" // a legitimate-use purpose takes no consent [design section 22.10]
	InvalidLanguage          = "language_invalid"    // notice language not one of the 23
)

// FieldError is one problem with a request: a code, a message and, when it concerns one member,
// the JSON pointer to it, such as /choices/1/purpose.
type FieldError struct {
	Code    string
	Message string
	Field   string // may be empty
}

// ErrInvalid is a 422: a reference or shape error with a code. Errors lists every independent
// problem found in the request, so a client can fix them all in one round trip. It is never
// empty, and its first entry is the one Error reports.
type ErrInvalid struct {
	Errors []FieldError
}

func (e *ErrInvalid) Error() string {
	head := e.Errors[0]
	if len(e.Errors) == 1 {
		return head.Code + ": " + head.Message
	}
	return fmt.Sprintf("%s: %s (and %d more)", head.Code, head.Message, len(e.Errors)-1)
}

func invalid(code, format string, args ...any) error {
	return &ErrInvalid{Errors: []FieldError{{Code: code, Message: fmt.Sprintf(format, args...)}}}
}

// invalidAt is invalid for the request member at field.
func invalidAt(field, code, format string, args ...any) error {
	return &ErrInvalid{Errors: []FieldError{{Code: code, Message: fmt.Sprintf(format, args...), Field: field}}}
}

// collect merges independent failures into one error. Non-nil errors that are not ErrInvalid
// win as they are: they are not the client's to fix.
func collect(errs ...error) error {
	var all []FieldError
	for _, err := range errs {
		if err == nil {
			continue
		}
		var inv *ErrInvalid
		if !errors.As(err, &inv) {
			return err
		}
		all = append(all, inv.Errors...)
	}
	if len(all) == 0 {
		return nil
	}
	return &ErrInvalid{Errors: all}
}

// ErrBadRequest is a 400: a caller bug, such as checking a purpose the config does not define.
// [design section 6]
type ErrBadRequest struct {
	Code    string
	Message string
}

func (e *ErrBadRequest) Error() string { return e.Code + ": " + e.Message }

// ErrForbidden is a 403.
var ErrForbidden = errors.New("forbidden")

// Captured is the response of a capture.
type Captured struct {
	Events   []consent.Event `json:"events"`
	Artefact *Artefact       `json:"artefact"`
}

// chain appends events to a locked principal's chain, numbering and linking them. [design section 11]
type chain struct {
	principal consent.Principal
	events    []consent.Event
}

func newChain(p *consent.Principal) *chain {
	return &chain{principal: *p}
}

// add sets n and prev on ev, hashes it and advances the head.
func (c *chain) add(ev consent.Event) (consent.Event, error) {
	ev.Principal = c.principal.ID
	ev.N = c.principal.N + 1
	ev.Prev = c.principal.Head
	h, err := consent.EventHash(ev)
	if err != nil {
		return consent.Event{}, err
	}
	c.principal.N, c.principal.Head = ev.N, &h
	c.events = append(c.events, ev)
	return ev, nil
}
