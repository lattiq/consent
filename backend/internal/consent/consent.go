// Package consent holds the domain: identifiers, enumerations, purposes,
// notices, policy, events, consent rows, and the pure functions that derive
// state and validity from them. It imports nothing but the standard library.
package consent

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// ID is a config identifier: purpose, notice, system, data item, channel.
type ID string

// Language is one of the 23 allowed codes (English and the Eighth Schedule).
type Language string

// Hash is "sha256:" followed by 64 lowercase hex digits.
type Hash string

var (
	principalRe = regexp.MustCompile(`^[A-Za-z0-9._:@-]{1,128}$`)
	idRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	hashRe      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// FiduciaryChain is the reserved principal id that carries config_published events.
const FiduciaryChain = ""

// ValidPrincipal reports whether s may identify a principal.
func ValidPrincipal(s string) bool { return principalRe.MatchString(s) }

// ValidID reports whether s may be a config identifier.
func ValidID(s string) bool { return idRe.MatchString(s) }

// ValidHash reports whether s is a well-formed Hash.
func ValidHash(s string) bool { return hashRe.MatchString(s) }

// English is the required language of every text.
const English Language = "en"

// Languages lists every allowed language code.
var Languages = []Language{
	"en", "as", "bn", "brx", "doi", "gu", "hi", "kn", "ks", "kok", "mai", "ml",
	"mni", "mr", "ne", "or", "pa", "sa", "sat", "sd", "ta", "te", "ur",
}

// ValidLanguage reports whether l is one of Languages.
func ValidLanguage(l Language) bool {
	return slices.Contains(Languages, l)
}

// Text is a per-language string.
type Text map[Language]string

// In returns the text in lang, falling back to English.
func (t Text) In(lang Language) string {
	if s, ok := t[lang]; ok {
		return s
	}
	return t[English]
}

// LegalBasis is Act s.4(1): consent or a s.7 legitimate use.
type LegalBasis string

const (
	BasisConsent       LegalBasis = "consent"
	BasisLegitimateUse LegalBasis = "legitimate_use"
)

// Validity is a whole number of years, months or days; zero value means until withdrawn.
type Validity struct {
	Years, Months, Days int
}

// IsZero reports an until-withdrawn validity.
func (v Validity) IsZero() bool { return v == Validity{} }

// End returns the expiry for a consent starting at since, or the zero time for until-withdrawn.
func (v Validity) End(since time.Time) time.Time {
	if v.IsZero() {
		return time.Time{}
	}
	return since.AddDate(v.Years, v.Months, v.Days)
}

var validityRe = regexp.MustCompile(`^P([0-9]{1,4})([YMD])$`)

// ParseValidity reads the config form: "PnY", "PnM", "PnD" or "" for until withdrawn. [DEF-1]
func ParseValidity(s string) (Validity, error) {
	if s == "" {
		return Validity{}, nil
	}
	m := validityRe.FindStringSubmatch(s)
	if m == nil {
		return Validity{}, fmt.Errorf("validity %q is not PnY, PnM or PnD", s)
	}
	n, _ := strconv.Atoi(m[1])
	switch m[2] {
	case "Y":
		return Validity{Years: n}, nil
	case "M":
		return Validity{Months: n}, nil
	default:
		return Validity{Days: n}, nil
	}
}

// String returns the config form, or "" for until withdrawn.
func (v Validity) String() string {
	switch {
	case v.Years != 0:
		return "P" + strconv.Itoa(v.Years) + "Y"
	case v.Months != 0:
		return "P" + strconv.Itoa(v.Months) + "M"
	case v.Days != 0:
		return "P" + strconv.Itoa(v.Days) + "D"
	}
	return ""
}

// MarshalJSON writes the config form, null for until withdrawn.
func (v Validity) MarshalJSON() ([]byte, error) {
	if v.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal(v.String())
}

// UnmarshalJSON reads the config form or null.
func (v *Validity) UnmarshalJSON(data []byte) error {
	var s *string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s == nil {
		*v = Validity{}
		return nil
	}
	parsed, err := ParseValidity(*s)
	if err != nil {
		return err
	}
	*v = parsed
	return nil
}

// Category is an Act s.9(3) category that bars a purpose for children by default. [DEF-4, design section 22.14]
type Category string

const (
	Tracking            Category = "tracking"
	BehaviouralMonitor  Category = "behavioural_monitoring"
	TargetedAdvertising Category = "targeted_advertising"
	NoCategory          Category = ""
)

// ChildBarredByDefault reports whether purposes of category c default to child_barred. [DEF-4]
func ChildBarredByDefault(c Category) bool {
	return c == Tracking || c == BehaviouralMonitor || c == TargetedAdvertising
}

// Purpose is one version of a purpose as published in a config version. [DEF-1 to DEF-4, DEF-6, DEF-8, DEF-9]
type Purpose struct {
	ID                       ID         `json:"id"`
	Version                  int        `json:"version"`
	Label                    Text       `json:"label"`
	Description              Text       `json:"description"`
	DataItems                []ID       `json:"data_items"`
	LegalBasis               LegalBasis `json:"legal_basis"`
	Clause                   string     `json:"clause,omitempty"` // s.7 clause when LegalBasis is legitimate use
	Mandatory                bool       `json:"mandatory"`
	Validity                 Validity   `json:"validity"`
	ChildBarred              bool       `json:"child_barred"`
	Category                 Category   `json:"category,omitempty"`
	ContinuesAfterWithdrawal Text       `json:"continues_after_withdrawal,omitempty"` // nil when processing stops on withdrawal
	Systems                  []ID       `json:"systems"`
	NeedsReconsent           bool       `json:"needs_reconsent"`
	Retired                  bool       `json:"retired"`
	ExpiryReminderDays       *int       `json:"expiry_reminder_days,omitempty"` // nil: use policy
}

// Mapped reports whether system is mapped to the purpose. [DEF-6]
func (p *Purpose) Mapped(system ID) bool {
	for _, s := range p.Systems {
		if s == system {
			return true
		}
	}
	return false
}

// ReminderDays returns the purpose's override or the policy value. [MAN-4]
func (p *Purpose) ReminderDays(pol Policy) int {
	if p.ExpiryReminderDays != nil {
		return *p.ExpiryReminderDays
	}
	return pol.ExpiryReminderDays
}

// Notice is one version of a notice. Purposes are pinned at the versions current when it was published. [DEF-5, DEF-7]
type Notice struct {
	ID           ID
	Version      int
	Purposes     map[ID]int // purpose id -> purpose version
	PurposeOrder []ID       // purposes in notice order, the order the {{#purposes}} section renders
	Links        NoticeLinks
	Texts        map[Language]Rendered
}

// Covers reports whether the notice covers purpose.
func (n *Notice) Covers(purpose ID) bool {
	_, ok := n.Purposes[purpose]
	return ok
}

// NoticeLinks are the R.3(c) means to withdraw, exercise rights and complain.
type NoticeLinks struct {
	Withdraw        string `json:"withdraw"`
	Rights          string `json:"rights"`
	ComplainToBoard string `json:"complain_to_board"`
	PrivacyPolicy   string `json:"privacy_policy,omitempty"` // optional
}

// Rendered is a notice or policy text after normalisation, with its hash.
type Rendered struct {
	Text              string `json:"text"`
	Hash              Hash   `json:"hash"`
	PrivacyPolicyHash Hash   `json:"privacy_policy_hash,omitempty"` // empty when the notice links no policy
}

// OldNoticeCapture is the policy for captures against a non-current notice version.
type OldNoticeCapture string

const (
	AcceptAndFlag OldNoticeCapture = "accept_and_flag"
	Refuse        OldNoticeCapture = "refuse"
)

// Policy holds the seven settings that loosen DPDPA defaults. [PRD section 2]
type Policy struct {
	PreselectOptional       bool             `json:"preselect_optional"`
	ExplicitAcceptMandatory bool             `json:"explicit_accept_mandatory"`
	OldNoticeCapture        OldNoticeCapture `json:"old_notice_capture"`
	MappedSystemsOnly       bool             `json:"mapped_systems_only"`
	ReaskAfterDeclineDays   int              `json:"reask_after_decline_days"`
	SupersededGraceDays     int              `json:"superseded_grace_days"`
	ExpiryReminderDays      int              `json:"expiry_reminder_days"`
	// PrincipalIDPattern, if set, is an RE2 expression every principal id must match in full,
	// on top of ValidPrincipal. It lets a fiduciary refuse ids that are not the opaque
	// pseudonyms it intends to send. [ADR 0011]
	PrincipalIDPattern string `json:"principal_id_pattern,omitempty"`

	principalRe *regexp.Regexp // PrincipalIDPattern, anchored; set by CompilePrincipalPattern
}

// CompilePrincipalPattern compiles PrincipalIDPattern so AllowsPrincipal can use it. Validation
// and rendering call it once for each config version; an invalid pattern is an error here and
// the policy then refuses every id.
func (p *Policy) CompilePrincipalPattern() error {
	p.principalRe = nil
	if p.PrincipalIDPattern == "" {
		return nil
	}
	re, err := regexp.Compile(`^(?:` + p.PrincipalIDPattern + `)$`)
	if err != nil {
		return err
	}
	p.principalRe = re
	return nil
}

// AllowsPrincipal reports whether id satisfies the policy's principal_id_pattern. With no
// pattern every id passes. A pattern that has not been compiled passes none.
func (p Policy) AllowsPrincipal(id string) bool {
	if p.PrincipalIDPattern == "" {
		return true
	}
	return p.principalRe != nil && p.principalRe.MatchString(id)
}

// ReaskAfter returns when a decline at declinedAt may be re-asked by a system or operator; zero when the policy disables the wait. [design section 22.5]
func (p Policy) ReaskAfter(declinedAt time.Time) time.Time {
	if p.ReaskAfterDeclineDays <= 0 {
		return time.Time{}
	}
	return declinedAt.AddDate(0, 0, p.ReaskAfterDeclineDays)
}

// GraceEnds returns when a consent superseded at supersededAt stops being valid. [MAN-3]
func (p Policy) GraceEnds(supersededAt time.Time) time.Time {
	return supersededAt.AddDate(0, 0, p.SupersededGraceDays)
}

// Fiduciary identifies the install's owner.
type Fiduciary struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ContactName  string `json:"contact_name"`
	ContactEmail string `json:"contact_email"`
	RightsLink   string `json:"rights_link,omitempty"` // message link for a consent purpose no notice covers [design section 14]
}

// Channel is a capture channel label. [CAP-6]
type Channel string

// DefaultChannels are the labels every config has; the fiduciary may add more. [CAP-6]
var DefaultChannels = []Channel{"app", "web", "branch", "call_centre", "whatsapp", "sms", "ivr", "cookie"}

// Method is how the notice was presented. [STO-2]
type Method string

const (
	MethodScreen    Method = "screen"
	MethodReadAloud Method = "read_aloud"
	MethodAPI       Method = "api"
	MethodImport    Method = "import"
)

// ValidMethod reports whether m is one of the four methods.
func ValidMethod(m Method) bool {
	return m == MethodScreen || m == MethodReadAloud || m == MethodAPI || m == MethodImport
}

// Choice is what the person chose for one purpose.
type Choice string

const (
	Accept  Choice = "accept"
	Decline Choice = "decline"
)

// ActorType is who made the choice. [CAP rules, STO-6]
type ActorType string

const (
	ActorPrincipal ActorType = "principal"
	ActorGuardian  ActorType = "guardian"
	ActorOperator  ActorType = "operator"
)

// Actor is the person or operator behind an event.
type Actor struct {
	Type         ActorType     `json:"type"`
	ID           string        `json:"id,omitempty"`
	Verification *Verification `json:"verification,omitempty"` // guardian only [CAP-4]
}

// Verification is the fiduciary's reference for a guardian check. The product records it, it does not verify.
type Verification struct {
	Method    string `json:"method"`
	Place     string `json:"place,omitempty"`
	Reference string `json:"reference"`
}

// Custom holds fiduciary-defined event fields. Values are strings, int64 within
// [-MaxInteger, MaxInteger], bool, nil, or nested Custom and []any of those.
// Floats and larger integers are rejected at capture. [STO-3, ADR-0003]
type Custom map[string]any

// MaxInteger bounds every integer in a hashed document so that RFC 8785
// implementations built on IEEE 754 doubles canonicalise it identically.
const MaxInteger = 1<<53 - 1

// ErrCustomValue is returned when a custom value is not in the allowed set.
var ErrCustomValue = errors.New("custom value must be string, integer within 2^53, boolean, null, object or array")

// CheckCustom validates c recursively. A number that arrived through encoding/json as a
// json.Number or an integral float64 counts as an integer when it lies within MaxInteger.
func CheckCustom(c Custom) error {
	for k, v := range c {
		if err := checkValue(v); err != nil {
			return fmt.Errorf("custom.%s: %w", k, err)
		}
	}
	return nil
}

func checkValue(v any) error {
	switch x := v.(type) {
	case nil, string, bool:
		return nil
	case int:
		return checkInt(int64(x))
	case int8, int16, int32:
		return nil
	case int64:
		return checkInt(x)
	case uint, uint64, uintptr:
		return checkUint(uint64Of(x))
	case uint8, uint16, uint32:
		return nil
	case float32:
		return checkFloat(float64(x))
	case float64:
		return checkFloat(x)
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return ErrCustomValue
		}
		return checkInt(n)
	case Custom:
		return CheckCustom(x)
	case map[string]any:
		return CheckCustom(Custom(x))
	case []any:
		for i, e := range x {
			if err := checkValue(e); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
		return nil
	}
	return ErrCustomValue
}

func uint64Of(v any) uint64 {
	switch x := v.(type) {
	case uint:
		return uint64(x)
	case uint64:
		return x
	default:
		return uint64(x.(uintptr))
	}
}

func checkInt(n int64) error {
	if n > MaxInteger || n < -MaxInteger {
		return ErrCustomValue
	}
	return nil
}

func checkUint(n uint64) error {
	if n > MaxInteger {
		return ErrCustomValue
	}
	return nil
}

func checkFloat(f float64) error {
	if f != math.Trunc(f) || math.IsInf(f, 0) || math.IsNaN(f) || math.Abs(f) > MaxInteger {
		return ErrCustomValue
	}
	return nil
}
