package engine

import (
	"context"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/jcs"
)

// ArtefactSchema is the artefact format version.
const ArtefactSchema = "consent-artefact/1"

// Artefact is the signed current state. [design section 12]
type Artefact struct {
	Schema        string                         `json:"schema"`
	Fiduciary     ArtefactFiduciary              `json:"fiduciary"`
	Principal     string                         `json:"principal"`
	ChildOrWard   bool                           `json:"child_or_ward"`
	AsOf          time.Time                      `json:"as_of"`
	Chain         Chain                          `json:"chain"`
	ConfigVersion int                            `json:"config_version"`
	Purposes      map[consent.ID]ArtefactPurpose `json:"purposes"`
	Signature     string                         `json:"signature,omitempty"`
}

// ArtefactFiduciary names the install's owner.
type ArtefactFiduciary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Chain is the principal's chain position.
type Chain struct {
	N    int64         `json:"n"`
	Head *consent.Hash `json:"head"`
}

// ArtefactPurpose is one purpose entry; fields follow the check result exactly.
type ArtefactPurpose struct {
	Label                    string             `json:"label"`
	State                    consent.State      `json:"state"`
	Valid                    bool               `json:"valid"`
	Basis                    consent.Basis      `json:"basis,omitempty"`
	Reason                   consent.Reason     `json:"reason,omitempty"`
	Until                    *time.Time         `json:"until,omitempty"`
	LegalBasis               consent.LegalBasis `json:"legal_basis"`
	Clause                   string             `json:"clause,omitempty"`
	PurposeVersion           int                `json:"purpose_version,omitempty"`
	Notice                   *consent.NoticeRef `json:"notice,omitempty"`
	Since                    *time.Time         `json:"since,omitempty"`
	Expires                  *time.Time         `json:"expires,omitempty"`
	GraceEnds                *time.Time         `json:"grace_ends,omitempty"`
	ReaskAfter               *time.Time         `json:"reask_after,omitempty"`
	Channel                  consent.Channel    `json:"channel,omitempty"`
	StaleNotice              bool               `json:"stale_notice"`
	NoticePending            bool               `json:"notice_pending"`
	ContinuesAfterWithdrawal string             `json:"continues_after_withdrawal,omitempty"`
}

// Artefact derives and signs the artefact for principal at now. A principal with no events gets
// chain n 0 and only the legitimate-use purposes. [MAN-1, CAP-5]
func (e *Engine) Artefact(ctx context.Context, principal string) (*Artefact, error) {
	if !consent.ValidPrincipal(principal) {
		return nil, invalid(InvalidPrincipal, "principal %q", principal)
	}
	cur, err := e.current()
	if err != nil {
		return nil, err
	}
	p, err := e.Store.Principal(ctx, principal)
	if err != nil {
		return nil, err
	}
	if p == nil {
		p = &consent.Principal{ID: principal}
	}
	rows, err := e.Store.ConsentsOf(ctx, principal)
	if err != nil {
		return nil, err
	}
	return e.artefact(p, rows, cur, e.now())
}

// artefact builds and signs the document from state already in hand. [design section 12]
func (e *Engine) artefact(p *consent.Principal, rows []consent.Consent, cur *config.Version, now time.Time) (*Artefact, error) {
	a := Derive(p, e.withNoticeHashes(rows), cur, e.Config, now)
	payload, err := jcs.Marshal(a)
	if err != nil {
		return nil, err
	}
	if a.Signature, err = e.Signer.Sign(payload); err != nil {
		return nil, err
	}
	return a, nil
}

// withNoticeHashes completes the notice references of rows read from the store, which pin a
// notice by id, version and language; the hashes are those of the published text. Rows built
// by this request already carry them and are left alone.
func (e *Engine) withNoticeHashes(rows []consent.Consent) []consent.Consent {
	out := make([]consent.Consent, len(rows))
	copy(out, rows)
	for i := range out {
		ref := out[i].Notice
		if ref == nil || ref.Hash != "" {
			continue
		}
		if n, ok := e.Config.Notice(ref.ID, ref.Version); ok {
			full := *ref
			full.Hash, full.PrivacyPolicyHash = n.Texts[ref.Language].Hash, n.Texts[ref.Language].PrivacyPolicyHash
			out[i].Notice = &full
		}
	}
	return out
}

// Derive builds the unsigned artefact: every purpose with a row plus every live legitimate-use
// purpose, each entry agreeing with consent.Check without the mapped-systems rule, since the
// artefact has no calling system. The verifier calls the same function. [design section 12, USE-3]
func Derive(p *consent.Principal, rows []consent.Consent, cur *config.Version, h consent.History, now time.Time) *Artefact {
	f := &cur.Bundle.File
	pol := f.Policy
	pol.MappedSystemsOnly = false
	a := &Artefact{
		Schema:        ArtefactSchema,
		Fiduciary:     ArtefactFiduciary{ID: f.Fiduciary.ID, Name: f.Fiduciary.Name},
		Principal:     p.ID,
		ChildOrWard:   p.ChildOrWard,
		AsOf:          now,
		Chain:         Chain{N: p.N, Head: p.Head},
		ConfigVersion: cur.Number,
		Purposes:      map[consent.ID]ArtefactPurpose{},
	}
	for i := range rows {
		row := &rows[i]
		def, ok := f.Purpose(row.Purpose)
		if !ok {
			continue
		}
		a.Purposes[row.Purpose] = purposeEntry(p, row, def, pol, h, now)
	}
	for i := range f.Purposes {
		def := &f.Purposes[i]
		if _, done := a.Purposes[def.ID]; done || def.LegalBasis != consent.BasisLegitimateUse || def.Retired {
			continue
		}
		a.Purposes[def.ID] = purposeEntry(p, nil, def, pol, h, now)
	}
	return a
}

func purposeEntry(p *consent.Principal, row *consent.Consent, def *consent.Purpose, pol consent.Policy, h consent.History, now time.Time) ArtefactPurpose {
	r := consent.Check(p, row, def, "", pol, h, now)
	entry := ArtefactPurpose{
		Label:      def.Label.In(p.Lang),
		State:      consent.Active,
		Valid:      r.Valid,
		Basis:      r.Basis,
		Reason:     r.Reason,
		Until:      timePtr(r.Until),
		LegalBasis: def.LegalBasis,
		Clause:     def.Clause,
	}
	if row == nil {
		return entry
	}
	d := consent.Derive(row, pol, h, now)
	entry.State = d.State
	entry.PurposeVersion = row.PurposeVersion
	entry.Notice = row.Notice
	entry.Since = timePtr(row.Since)
	entry.Expires = timePtr(d.ExpiresAt)
	entry.GraceEnds = timePtr(d.GraceEnds)
	entry.ReaskAfter = timePtr(d.ReaskAfter)
	entry.Channel = row.Channel
	entry.StaleNotice = row.StaleNotice
	entry.NoticePending = row.NoticePending
	if def.ContinuesAfterWithdrawal != nil {
		lang := consent.English
		if row.Notice != nil {
			lang = row.Notice.Language
		}
		entry.ContinuesAfterWithdrawal = def.ContinuesAfterWithdrawal.In(lang)
	}
	return entry
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// History pages a principal's events. [Prove]
func (e *Engine) History(ctx context.Context, principal string, after int64, limit int) ([]consent.Event, error) {
	if !consent.ValidPrincipal(principal) {
		return nil, invalid(InvalidPrincipal, "principal %q", principal)
	}
	return e.Store.Events(ctx, principal, after, limit)
}
