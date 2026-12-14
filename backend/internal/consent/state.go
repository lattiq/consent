package consent

import "time"

// Base is the coarse state stored on a consent row.
type Base string

const (
	BaseGiven      Base = "given"
	BaseDeclined   Base = "declined"
	BaseWithdrawn  Base = "withdrawn"
	BaseExpired    Base = "expired"
	BaseSuperseded Base = "superseded"
)

// State is the visible state of one purpose for one principal. [PRD section 3.1]
type State string

const (
	NeverAsked      State = "never_asked"
	Active          State = "active"
	StateDeclined   State = "declined"
	StateWithdrawn  State = "withdrawn"
	StateExpired    State = "expired"
	StateSuperseded State = "superseded"
)

// Reason explains a not-valid check. [USE-2]
type Reason string

const (
	ReasonNeverAsked     Reason = "never_asked"
	ReasonDeclined       Reason = "declined"
	ReasonWithdrawn      Reason = "withdrawn"
	ReasonExpired        Reason = "expired"
	ReasonSuperseded     Reason = "superseded"
	ReasonChildBarred    Reason = "child_barred"
	ReasonPurposeRetired Reason = "purpose_retired"
	ReasonNotMapped      Reason = "not_mapped"
)

// Basis explains why a check is valid.
type Basis string

const (
	ValidByConsent       Basis = "consent"
	ValidByLegitimateUse Basis = "legitimate_use"
	ValidByLaw           Basis = "law" // withdrawn, continues under DEF-3
)

// Consent is the projection row for one (principal, purpose). [design section 4]
type Consent struct {
	Principal      string
	Purpose        ID
	Base           Base
	PurposeVersion int
	EventID        string
	At             time.Time
	Since          time.Time
	ExpiresAt      time.Time // zero for until-withdrawn
	ReaskAfter     time.Time // set with Base declined, from the policy then in force
	GraceEnds      time.Time // set by the grace job at supersession, from the policy then in force
	Notice         *NoticeRef
	StaleNotice    bool
	NoticePending  bool
	RemindedAt     time.Time
	Channel        Channel
}

// Principal is the per-person row: flag, last notice language and chain head.
type Principal struct {
	ID          string
	ChildOrWard bool
	Lang        Language
	N           int64
	Head        *Hash
}

// History answers when a purpose version was superseded by a later version needing re-consent.
// Implemented by config.History; defined here so the derivation stays dependency-free.
type History interface {
	// SupersededAt returns the earliest publish time of a version of purpose greater than
	// version with needs_reconsent set, and false when there is none.
	SupersededAt(purpose ID, version int) (time.Time, bool)
}

// Derived is the visible state with its time bounds.
type Derived struct {
	State      State
	GraceEnds  time.Time // superseded
	ReaskAfter time.Time // declined
	ExpiresAt  time.Time // active with duration, or expired
}

// Derive computes the visible state of row (nil for never asked) at now.
// Windows stored on the row (ReaskAfter, GraceEnds) win over pol; pol is used
// only for a supersession the grace job has not yet stamped. [design section 6, ADR-0001]
//
//	none              -> never_asked
//	base declined     -> declined, reask_after as stored
//	base withdrawn    -> withdrawn
//	base expired      -> expired
//	base superseded   -> superseded, grace_ends as stored
//	base given:
//	  expires_at <= now                       -> expired
//	  grace_ends stored                       -> superseded, grace_ends as stored
//	  supersededAt(purpose, version) = s      -> superseded, grace_ends = s + grace days
//	  else                                    -> active
func Derive(row *Consent, pol Policy, h History, now time.Time) Derived {
	if row == nil {
		return Derived{State: NeverAsked}
	}
	switch row.Base {
	case BaseDeclined:
		return Derived{State: StateDeclined, ReaskAfter: row.ReaskAfter}
	case BaseWithdrawn:
		return Derived{State: StateWithdrawn}
	case BaseExpired:
		return Derived{State: StateExpired, ExpiresAt: row.ExpiresAt}
	case BaseSuperseded:
		return Derived{State: StateSuperseded, GraceEnds: row.GraceEnds}
	}
	if !row.ExpiresAt.IsZero() && !row.ExpiresAt.After(now) {
		return Derived{State: StateExpired, ExpiresAt: row.ExpiresAt}
	}
	if !row.GraceEnds.IsZero() {
		return Derived{State: StateSuperseded, GraceEnds: row.GraceEnds}
	}
	if s, ok := h.SupersededAt(row.Purpose, row.PurposeVersion); ok {
		return Derived{State: StateSuperseded, GraceEnds: pol.GraceEnds(s)}
	}
	return Derived{State: Active, ExpiresAt: row.ExpiresAt}
}

// Result is one check answer. [USE-1, USE-2]
type Result struct {
	Principal string
	Purpose   ID
	Valid     bool
	Basis     Basis
	Until     time.Time // zero when unbounded
	Reason    Reason
}

// Check computes validity for one principal and purpose for the calling system.
// principal is nil when the person has no row; row is nil when never asked. [design section 6]
//
//	policy.mapped_systems_only and system not mapped      -> not valid, not_mapped
//	purpose retired                                       -> not valid, purpose_retired
//	principal child or ward and purpose child-barred      -> not valid, child_barred
//	legal basis legitimate use                            -> valid, basis legitimate_use
//	state active                                          -> valid, basis consent, until expires_at
//	state superseded and now < grace_ends                 -> valid, basis consent, until grace_ends
//	state withdrawn and purpose continues after withdrawal -> valid, basis law
//	otherwise                                             -> not valid, reason = state
func Check(principal *Principal, row *Consent, p *Purpose, system ID, pol Policy, h History, now time.Time) Result {
	r := Result{Purpose: p.ID}
	switch {
	case principal != nil:
		r.Principal = principal.ID
	case row != nil:
		r.Principal = row.Principal
	}
	switch {
	case pol.MappedSystemsOnly && !p.Mapped(system):
		r.Reason = ReasonNotMapped
	case p.Retired:
		r.Reason = ReasonPurposeRetired
	case principal != nil && principal.ChildOrWard && p.ChildBarred:
		r.Reason = ReasonChildBarred
	case p.LegalBasis == BasisLegitimateUse:
		r.Valid, r.Basis = true, ValidByLegitimateUse
	default:
		d := Derive(row, pol, h, now)
		switch {
		case d.State == Active:
			r.Valid, r.Basis, r.Until = true, ValidByConsent, d.ExpiresAt
		case d.State == StateSuperseded && now.Before(d.GraceEnds):
			r.Valid, r.Basis, r.Until = true, ValidByConsent, d.GraceEnds
		case d.State == StateWithdrawn && p.ContinuesAfterWithdrawal != nil:
			r.Valid, r.Basis = true, ValidByLaw
		default:
			r.Reason = Reason(d.State)
		}
	}
	return r
}

// Project returns the consent row that event e leaves behind for its purpose, given the row
// before it (nil when never asked), the validity of the pinned purpose version and the policy in
// force at e. It is the one projection both the engine (at write) and the verifier (at replay)
// use, so a replayed chain reaches the stored row. [design sections 4 and 11]
func Project(prev *Consent, e *Event, validity Validity, pol Policy) Consent {
	row := Consent{
		Principal:      e.Principal,
		Purpose:        e.Purpose,
		PurposeVersion: e.PurposeVersion,
		EventID:        e.ID,
		At:             e.At,
		Channel:        e.Channel,
	}
	if prev != nil {
		row.Since, row.ExpiresAt, row.Notice = prev.Since, prev.ExpiresAt, prev.Notice
		row.StaleNotice, row.NoticePending = prev.StaleNotice, prev.NoticePending
		if e.Channel == "" {
			row.Channel = prev.Channel
		}
	}
	switch {
	case e.Type == Expired:
		row.Base = BaseExpired
	case e.Type == Superseded:
		row.Base = BaseSuperseded
		if e.GraceEnds != nil {
			row.GraceEnds = *e.GraceEnds
		}
	case e.Type == Withdrawn:
		row.Base = BaseWithdrawn
		row.ExpiresAt = time.Time{}
		row.StaleNotice, row.NoticePending = flag(e.StaleNotice), false
		if e.Notice != nil {
			row.Notice = e.Notice
		}
	case e.Choice == Decline:
		row.Base = BaseDeclined
		row.Since, row.ExpiresAt = time.Time{}, time.Time{}
		row.ReaskAfter = pol.ReaskAfter(e.At)
		row.StaleNotice, row.NoticePending = flag(e.StaleNotice), false
		if e.Notice != nil {
			row.Notice = e.Notice
		}
	default:
		row.Base = BaseGiven
		row.Since = e.At
		if e.Import != nil {
			row.Since = e.Import.OriginalAt
		}
		row.ExpiresAt = validity.End(row.Since)
		row.Notice, row.StaleNotice, row.NoticePending = e.Notice, flag(e.StaleNotice), e.Type == Imported
	}
	return row
}

func flag(b *bool) bool { return b != nil && *b }
