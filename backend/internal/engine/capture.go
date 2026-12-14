package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/store"
)

// Capture validates the request against config and policy, applies the capture rules, derives event
// types from prior state, appends events and message events atomically together with the finished
// idempotency row when req.Idem is set, and returns the new artefact. On refusal or error the handler
// calls Idempotency.Abandon. [CAP-1 to CAP-7, design section 7]
func (e *Engine) Capture(ctx context.Context, c Caller, req Capture) (_ *Captured, err error) {
	ctx, span := obs.Start(ctx, "engine.Capture")
	defer func() { obs.End(span, err) }()
	cur, err := e.current()
	if err != nil {
		return nil, err
	}
	cp, err := e.prepare(c, cur, req)
	if err != nil {
		return nil, err
	}
	var out *Captured
	err = e.Store.Append(ctx, req.Principal, func(p *consent.Principal, rows []consent.Consent) (*store.WriteSet, error) {
		ws, captured, err := cp.apply(p, rows)
		if err != nil {
			return nil, err
		}
		out = captured
		return ws, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// capture is one request after the checks that need no principal state. [design section 7, steps 1 to 3]
type capture struct {
	e       *Engine
	cur     *config.Version
	req     Capture
	system  string
	notice  *consent.Notice // nil when the request carries none
	choices []choice
}

// choice is one purpose choice with the purpose definitions it resolves to.
type choice struct {
	ChoiceReq
	purpose *consent.Purpose // definition in force
	version int              // pinned by the notice, else the one in force
	pinned  *consent.Purpose // definition at the pinned version
}

// prepare resolves references and applies the section 13 identity rules. Every failure is a 422.
func (e *Engine) prepare(c Caller, cur *config.Version, req Capture) (*capture, error) {
	pol := cur.Bundle.File.Policy
	var errs []error
	switch {
	case !consent.ValidPrincipal(req.Principal):
		errs = append(errs, invalidAt("/principal", InvalidPrincipal, "principal %q", req.Principal))
	case !pol.AllowsPrincipal(req.Principal):
		errs = append(errs, invalidAt("/principal", InvalidPrincipal, "principal %q does not match policy.principal_id_pattern", req.Principal))
	}
	if err := checkActor(req.Actor); err != nil {
		errs = append(errs, err)
	}
	if !consent.ValidMethod(req.Method) || (req.Method == consent.MethodImport) != (req.Import != nil) {
		errs = append(errs, invalidAt("/method", InvalidMethod, "method %q with import %v", req.Method, req.Import != nil))
	}
	if !cur.Bundle.File.ChannelSet()[req.Channel] {
		errs = append(errs, invalidAt("/channel", InvalidChannelUnknown, "channel %q", req.Channel))
	}
	if err := consent.CheckCustom(req.Custom); err != nil {
		errs = append(errs, invalidAt("/custom", InvalidCustomValueType, "%v", err))
	}
	recordedBy, err := recordedBy(c, req.Actor, req.RecordedBy)
	if err != nil {
		errs = append(errs, err)
	}
	req.RecordedBy = recordedBy
	cp := &capture{e: e, cur: cur, req: req, system: c.system()}
	if req.Notice != nil {
		if cp.notice, err = e.resolveNotice(*req.Notice); err != nil {
			errs = append(errs, err)
		} else {
			// The event records the privacy policy hash of the published text even when the request
			// omitted it, so the stored reference equals the one the artefact rebuilds from the config.
			ref := *req.Notice
			ref.PrivacyPolicyHash = cp.notice.Texts[ref.Language].PrivacyPolicyHash
			cp.req.Notice = &ref
		}
	}
	if req.Notice == nil || cp.notice != nil {
		// Choices are judged against the notice; with a notice that failed they would only add noise.
		var choiceErr error
		cp.choices, choiceErr = e.resolveChoices(cur, cp.notice, req)
		errs = append(errs, choiceErr)
	}
	if err := collect(errs...); err != nil {
		return nil, err
	}
	return cp, nil
}

func checkActor(a consent.Actor) error {
	switch a.Type {
	case consent.ActorPrincipal:
		return nil
	case consent.ActorGuardian, consent.ActorOperator:
		if a.ID == "" {
			return invalidAt("/actor/id", InvalidActor, "%s actor needs an id", a.Type)
		}
		return nil
	}
	return invalidAt("/actor/type", InvalidActor, "actor type %q", a.Type)
}

// recordedBy applies the section 13 rules: a staff token records its subject (a supplied value must
// match, an operator actor must be the subject); a system key records what the branch app supplies,
// defaulting to the operator actor's id. [STO-6, design section 13]
func recordedBy(c Caller, actor consent.Actor, supplied *consent.RecordedBy) (*consent.RecordedBy, error) {
	if c.Subject != "" {
		if supplied != nil && supplied.Subject != c.Subject {
			return nil, invalidAt("/recorded_by/subject", InvalidRecordedByMismatch, "recorded_by.subject %q is not the token subject", supplied.Subject)
		}
		if actor.Type == consent.ActorOperator && actor.ID != c.Subject {
			return nil, invalidAt("/actor/id", InvalidRecordedByMismatch, "operator actor %q is not the token subject", actor.ID)
		}
		return &consent.RecordedBy{Subject: c.Subject}, nil
	}
	if supplied == nil && actor.Type == consent.ActorOperator {
		return &consent.RecordedBy{Subject: actor.ID}, nil
	}
	return supplied, nil
}

// resolveNotice checks a submitted notice reference names published text with the right hash. [STO-7, CAP-1]
func (e *Engine) resolveNotice(ref consent.NoticeRef) (*consent.Notice, error) {
	if !consent.ValidLanguage(ref.Language) {
		return nil, invalidAt("/notice/language", InvalidLanguage, "language %q", ref.Language)
	}
	n, ok := e.Config.Notice(ref.ID, ref.Version)
	if !ok {
		return nil, invalidAt("/notice", InvalidNoticeUnknown, "notice %s version %d", ref.ID, ref.Version)
	}
	text, ok := n.Texts[ref.Language]
	if !ok {
		return nil, invalidAt("/notice/language", InvalidNoticeUnknown, "notice %s version %d has no %s text", ref.ID, ref.Version, ref.Language)
	}
	if text.Hash != ref.Hash || (ref.PrivacyPolicyHash != "" && ref.PrivacyPolicyHash != text.PrivacyPolicyHash) {
		return nil, invalidAt("/notice/hash", InvalidNoticeHashMismatch, "notice %s version %d %s hashes to %s", ref.ID, ref.Version, ref.Language, text.Hash)
	}
	return n, nil
}

// resolveChoices checks every purpose exists, takes consent, is chosen once and is covered by the notice.
func (e *Engine) resolveChoices(cur *config.Version, n *consent.Notice, req Capture) ([]choice, error) {
	if len(req.Choices) == 0 {
		return nil, invalidAt("/choices", InvalidChoice, "no choices")
	}
	seen := map[consent.ID]bool{}
	out := make([]choice, 0, len(req.Choices))
	var errs []error
	for i, cr := range req.Choices {
		ch, err := e.resolveChoice(cur, n, req, cr, fmt.Sprintf("/choices/%d", i), seen)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, ch)
	}
	if err := collect(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

// resolveChoice checks one choice; field is its JSON pointer.
func (e *Engine) resolveChoice(cur *config.Version, n *consent.Notice, req Capture, cr ChoiceReq, field string, seen map[consent.ID]bool) (choice, error) {
	if cr.Choice != consent.Accept && cr.Choice != consent.Decline {
		return choice{}, invalidAt(field+"/choice", InvalidChoice, "choice %q for %s", cr.Choice, cr.Purpose)
	}
	if seen[cr.Purpose] {
		return choice{}, invalidAt(field+"/purpose", InvalidChoice, "purpose %s chosen twice", cr.Purpose)
	}
	seen[cr.Purpose] = true
	p, ok := cur.Bundle.File.Purpose(cr.Purpose)
	if !ok {
		return choice{}, invalidAt(field+"/purpose", InvalidPurposeUnknown, "purpose %s", cr.Purpose)
	}
	if p.LegalBasis != consent.BasisConsent {
		return choice{}, invalidAt(field+"/purpose", InvalidPurposeNotConsent, "purpose %s has legal basis %s", cr.Purpose, p.LegalBasis)
	}
	ch := choice{ChoiceReq: cr, purpose: p, version: p.Version, pinned: p}
	if n != nil {
		v, ok := n.Purposes[cr.Purpose]
		if !ok {
			return choice{}, invalidAt(field+"/purpose", InvalidNoticePurposeMismatch, "notice %s version %d does not cover %s", n.ID, n.Version, cr.Purpose)
		}
		ch.version = v
		if ch.pinned, ok = e.Config.PurposeAt(cr.Purpose, v); !ok {
			return choice{}, invalidAt(field+"/purpose", InvalidNoticeUnknown, "notice %s version %d pins %s at an unpublished version %d", n.ID, n.Version, cr.Purpose, v)
		}
	} else if cr.Choice == consent.Accept && req.Import == nil {
		return choice{}, invalidAt("/notice", InvalidNoticeRequired, "accept of %s without a notice", cr.Purpose)
	}
	return ch, nil
}

// apply runs under the principal lock: the capture rules, then the events and rows. [design section 7, steps 3 and 4]
func (cap *capture) apply(p *consent.Principal, rows []consent.Consent) (*store.WriteSet, *Captured, error) {
	now := cap.e.now()
	pol := cap.cur.Bundle.File.Policy
	req := cap.req
	child := p.ChildOrWard
	if req.ChildOrWard != nil {
		child = *req.ChildOrWard
	}
	byPurpose := indexRows(rows)
	if refusals := cap.refusals(p, child, byPurpose, now); len(refusals) > 0 {
		return nil, nil, &ErrRefused{Refusals: refusals}
	}

	ch := newChain(p)
	var events []consent.Event
	var upserts []consent.Consent
	for _, c := range cap.choices {
		prior := byPurpose[c.Purpose]
		ev, err := ch.add(cap.event(c, prior, child, now, pol))
		if err != nil {
			return nil, nil, err
		}
		events = append(events, ev)
		row := consent.Project(prior, &ev, c.pinned.Validity, pol)
		upserts = append(upserts, row)
		byPurpose[c.Purpose] = &row
		if msg, ok := cap.e.message(cap.cur, ev, cap.language(p), cap.system, now); ok {
			if _, err := ch.add(msg); err != nil {
				return nil, nil, err
			}
		}
	}
	ch.principal.ChildOrWard = child
	ch.principal.Lang = cap.language(p)

	artefact, err := cap.e.artefact(&ch.principal, valuesOf(byPurpose), cap.cur, now)
	if err != nil {
		return nil, nil, err
	}
	out := &Captured{Events: events, Artefact: artefact}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, nil, err
	}
	ws := &store.WriteSet{Events: ch.events, Upserts: upserts, Principal: ch.principal, Idempotency: req.Idem.finish(http.StatusCreated, body)}
	return ws, out, nil
}

// language is the notice language when the capture carries one, else the principal's last. [design section 14]
func (cap *capture) language(p *consent.Principal) consent.Language {
	if cap.req.Notice != nil {
		return cap.req.Notice.Language
	}
	return p.Lang
}

// refusals applies the capture rules in order and returns every refusal. [design section 7, section 22.5 to 22.7, 22.15]
func (cap *capture) refusals(p *consent.Principal, child bool, rows map[consent.ID]*consent.Consent, now time.Time) []Refusal {
	req, pol := cap.req, cap.cur.Bundle.File.Policy
	switch req.Actor.Type {
	case consent.ActorPrincipal:
		if p.ChildOrWard || child {
			return []Refusal{{Code: RefuseGuardianRequired}}
		}
	case consent.ActorGuardian:
		if req.ChildOrWard == nil || !*req.ChildOrWard {
			return []Refusal{{Code: RefuseGuardianRequired}}
		}
	}
	var out []Refusal
	refuse := func(purpose consent.ID, code string) { out = append(out, Refusal{Purpose: purpose, Code: code}) }
	for _, c := range cap.choices {
		switch {
		case c.Preselected && (!pol.PreselectOptional || (pol.ExplicitAcceptMandatory && c.purpose.Mandatory)):
			refuse(c.Purpose, RefusePreselectionNotAllowed)
		case c.purpose.Retired:
			refuse(c.Purpose, RefusePurposeRetired)
		case c.Choice == consent.Accept && child && c.purpose.ChildBarred:
			refuse(c.Purpose, RefuseChildBarred)
		case c.Choice == consent.Accept && req.Actor.Type != consent.ActorPrincipal && reaskTooSoon(rows[c.Purpose], now):
			out = append(out, Refusal{Purpose: c.Purpose, Code: RefuseReaskTooSoon, ReaskAfter: rows[c.Purpose].ReaskAfter})
		case cap.notice != nil && !cap.e.Config.IsCurrentNotice(cap.notice.ID, cap.notice.Version) && cap.staleRefused(c):
			refuse(c.Purpose, RefuseNoticeNotCurrent)
		}
	}
	return out
}

func reaskTooSoon(row *consent.Consent, now time.Time) bool {
	return row != nil && row.Base == consent.BaseDeclined && now.Before(row.ReaskAfter)
}

// staleRefused decides a capture against a non-current notice: refused when the pinned purpose version
// has since been superseded by one needing re-consent, or when policy says refuse. [design section 22.7]
func (cap *capture) staleRefused(c choice) bool {
	if _, superseded := cap.e.Config.SupersededAt(c.Purpose, c.version); superseded {
		return true
	}
	return cap.cur.Bundle.File.Policy.OldNoticeCapture == consent.Refuse
}

// event builds the consent event for one choice; the type comes from the prior state. [design section 5, ADR-0005]
func (cap *capture) event(c choice, prior *consent.Consent, child bool, now time.Time, pol consent.Policy) consent.Event {
	req := cap.req
	ev := consent.Event{
		ID:             newID(now),
		At:             now,
		ConfigVersion:  cap.cur.Number,
		System:         cap.system,
		Purpose:        c.Purpose,
		PurposeVersion: c.version,
		Choice:         c.Choice,
		Notice:         req.Notice,
		Channel:        req.Channel,
		Method:         req.Method,
		Actor:          &req.Actor,
		RecordedBy:     req.RecordedBy,
		ChildOrWard:    &child,
		Preselected:    &c.Preselected,
		StaleNotice:    boolPtr(cap.notice != nil && !cap.e.Config.IsCurrentNotice(cap.notice.ID, cap.notice.Version)),
		Import:         req.Import,
	}
	if len(req.Custom) > 0 {
		ev.Custom = req.Custom
	}
	if req.Import != nil {
		ev.Type = consent.Imported
		return ev
	}
	d := consent.Derive(prior, pol, cap.e.Config, now)
	ev.Type = consent.EventFor(d.State, prior != nil && !prior.ExpiresAt.IsZero(), c.Choice)
	return ev
}

func boolPtr(b bool) *bool { return &b }

func indexRows(rows []consent.Consent) map[consent.ID]*consent.Consent {
	m := make(map[consent.ID]*consent.Consent, len(rows))
	for i := range rows {
		m[rows[i].Purpose] = &rows[i]
	}
	return m
}

func valuesOf(m map[consent.ID]*consent.Consent) []consent.Consent {
	out := make([]consent.Consent, 0, len(m))
	for _, r := range m {
		out = append(out, *r)
	}
	return out
}
