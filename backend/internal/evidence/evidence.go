// Package evidence builds and verifies the signed export. Verify needs no
// store: everything it checks is inside the document plus a JWK set.
// [STO-4, STO-8]
package evidence

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/jcs"
	"github.com/lattiq/consent/backend/internal/notice"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
)

// Schema is the export format version.
const Schema = "consent-evidence/1"

// Document is the export. [design section 11]
type Document struct {
	Schema         string                   `json:"schema"`
	ExportedAt     time.Time                `json:"exported_at"`
	Fiduciary      engine.ArtefactFiduciary `json:"fiduciary"`
	Principal      string                   `json:"principal"`
	Chain          engine.Chain             `json:"chain"`
	ConfigVersions []ConfigRef              `json:"config_versions"`
	Notices        []NoticeText             `json:"notices"`
	Events         []consent.Event          `json:"events"`
	Checks         []store.CheckRecord      `json:"checks,omitempty"`
	Artefact       engine.Artefact          `json:"artefact"`
	Signature      string                   `json:"signature,omitempty"`
}

// ConfigRef carries enough of a config version to re-derive state offline.
type ConfigRef struct {
	Version     int                            `json:"version"`
	Hash        consent.Hash                   `json:"hash"`
	PublishedAt time.Time                      `json:"published_at"`
	Purposes    map[consent.ID]consent.Purpose `json:"purposes"`
	Policy      consent.Policy                 `json:"policy"`
}

// NoticeText is one referenced notice version in one language, with the purposes it pinned so a
// replay can clear notice_pending the way the engine did. [design section 22.12]
type NoticeText struct {
	ID                consent.ID         `json:"id"`
	Version           int                `json:"version"`
	Language          consent.Language   `json:"language"`
	Hash              consent.Hash       `json:"hash"`
	PrivacyPolicyHash consent.Hash       `json:"privacy_policy_hash,omitempty"`
	Purposes          map[consent.ID]int `json:"purposes,omitempty"`
	Text              string             `json:"text"`
}

// Check names one verification step.
type Check string

const (
	CheckSignature   Check = "signature"
	CheckEventHashes Check = "event_hashes"
	CheckChainLinks  Check = "chain_links"
	CheckChainHead   Check = "chain_head"
	CheckArtefactSig Check = "artefact_signature"
	CheckNoticeHash  Check = "notice_hashes"
	CheckDerivation  Check = "artefact_derivation"
)

// Checks lists every step in the order Verify runs them. The first six are the SDK checks;
// artefact_derivation replays the events and is run by the server and the CLI only.
var Checks = []Check{CheckSignature, CheckEventHashes, CheckChainLinks, CheckChainHead, CheckArtefactSig, CheckNoticeHash, CheckDerivation}

// Failure is one failed step.
type Failure struct {
	Check   Check  `json:"check"`
	Message string `json:"message"`
	EventID string `json:"event_id,omitempty"`
}

// Report is the verification result.
type Report struct {
	OK       bool      `json:"ok"`
	Checks   []Check   `json:"checks"`
	Failures []Failure `json:"failures"`
}

// ErrNoticeMissing is returned by Export when an event references a notice no config version holds.
var ErrNoticeMissing = errors.New("evidence: referenced notice text not published")

// Export assembles the document from what the handler read: the signed artefact as of now, the
// whole chain, every config version (purposes and policy only) and every notice text an event
// references. Every version travels, not only the referenced ones, because a later version can
// supersede a purpose without any event naming it. [STO-8, design section 11]
func Export(a *engine.Artefact, events []consent.Event, versions []config.Version, checks []store.CheckRecord) (*Document, error) {
	d := &Document{
		Schema:     Schema,
		ExportedAt: a.AsOf,
		Fiduciary:  a.Fiduciary,
		Principal:  a.Principal,
		Chain:      a.Chain,
		Events:     events,
		Checks:     checks,
		Artefact:   *a,
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Number < versions[j].Number })
	for _, v := range versions {
		d.ConfigVersions = append(d.ConfigVersions, ConfigRef{Version: v.Number, Hash: v.Hash, PublishedAt: v.PublishedAt, Purposes: v.Bundle.File.PurposesByID(), Policy: v.Bundle.File.Policy})
	}
	seen := map[consent.NoticeRef]bool{}
	for _, ev := range events {
		if ev.Notice == nil || seen[*ev.Notice] {
			continue
		}
		seen[*ev.Notice] = true
		text, ok := noticeText(versions, *ev.Notice)
		if !ok {
			return nil, fmt.Errorf("%w: %s version %d (%s) on event %s", ErrNoticeMissing, ev.Notice.ID, ev.Notice.Version, ev.Notice.Language, ev.ID)
		}
		d.Notices = append(d.Notices, text)
	}
	return d, nil
}

// noticeText finds the published text for a reference in the first version that carries it.
func noticeText(versions []config.Version, ref consent.NoticeRef) (NoticeText, bool) {
	for i := range versions {
		v := &versions[i]
		n, ok := v.Bundle.File.Notice(ref.ID)
		if !ok || n.Version != ref.Version {
			continue
		}
		r, ok := v.Bundle.Rendered(ref.ID, ref.Version, ref.Language)
		if !ok {
			return NoticeText{}, false
		}
		pinned := map[consent.ID]int{}
		for _, id := range n.Purposes {
			if p, ok := v.Bundle.File.Purpose(id); ok {
				pinned[id] = p.Version
			}
		}
		return NoticeText{ID: ref.ID, Version: ref.Version, Language: ref.Language, Hash: r.Hash, PrivacyPolicyHash: r.PrivacyPolicyHash, Purposes: pinned, Text: r.Text}, true
	}
	return NoticeText{}, false
}

// Sign canonicalises d without its signature and sets it.
func Sign(d *Document, s sign.Signer) error {
	d.Signature = ""
	payload, err := jcs.Marshal(d)
	if err != nil {
		return err
	}
	d.Signature, err = s.Sign(payload)
	return err
}

// Verify runs every check against keys. The signature check also requires
// d.ExportedAt to lie within the signing key's validity window. [ADR-0003]
func Verify(d *Document, keys *sign.Set) Report {
	v := &verifier{d: d}
	v.signature(keys)
	hashes := v.eventHashes()
	v.chainLinks(hashes)
	v.chainHead(hashes)
	v.artefactSignature(keys)
	v.noticeHashes()
	v.derivation()
	return Report{OK: len(v.failures) == 0, Checks: Checks, Failures: v.failures}
}

type verifier struct {
	d        *Document
	failures []Failure
}

func (v *verifier) fail(c Check, eventID, format string, args ...any) {
	v.failures = append(v.failures, Failure{Check: c, Message: fmt.Sprintf(format, args...), EventID: eventID})
}

func (v *verifier) signature(keys *sign.Set) {
	if v.d.Schema != Schema {
		v.fail(CheckSignature, "", "schema %q is not %s", v.d.Schema, Schema)
	}
	unsigned := *v.d
	unsigned.Signature = ""
	payload, err := jcs.Marshal(unsigned)
	if err != nil {
		v.fail(CheckSignature, "", "canonicalise: %v", err)
		return
	}
	if err := keys.Verify(v.d.Signature, payload, v.d.ExportedAt); err != nil {
		v.fail(CheckSignature, "", "%v", err)
	}
}

// eventHashes recomputes every event's hash and checks positions and ownership. [STO-4]
func (v *verifier) eventHashes() []consent.Hash {
	hashes := make([]consent.Hash, len(v.d.Events))
	for i, ev := range v.d.Events {
		if ev.N != int64(i+1) {
			v.fail(CheckEventHashes, ev.ID, "event at position %d carries n = %d", i+1, ev.N)
		}
		if ev.Principal != v.d.Principal {
			v.fail(CheckEventHashes, ev.ID, "event belongs to principal %q", ev.Principal)
		}
		h, err := consent.EventHash(ev)
		if err != nil {
			v.fail(CheckEventHashes, ev.ID, "%v", err)
		}
		hashes[i] = h
	}
	return hashes
}

func (v *verifier) chainLinks(hashes []consent.Hash) {
	for i, ev := range v.d.Events {
		switch {
		case i == 0 && ev.Prev != nil:
			v.fail(CheckChainLinks, ev.ID, "first event carries prev")
		case i > 0 && (ev.Prev == nil || *ev.Prev != hashes[i-1]):
			v.fail(CheckChainLinks, ev.ID, "prev does not match the hash of event %d", i)
		}
	}
}

func (v *verifier) chainHead(hashes []consent.Hash) {
	d := v.d
	if d.Chain.N != int64(len(d.Events)) {
		v.fail(CheckChainHead, "", "chain.n is %d but the document holds %d events", d.Chain.N, len(d.Events))
	}
	switch {
	case len(hashes) == 0 && d.Chain.Head != nil:
		v.fail(CheckChainHead, "", "head set on an empty chain")
	case len(hashes) > 0 && (d.Chain.Head == nil || *d.Chain.Head != hashes[len(hashes)-1]):
		v.fail(CheckChainHead, "", "head does not match the hash of the last event")
	}
	if d.Artefact.Chain.N != d.Chain.N || !consent.SameHash(d.Artefact.Chain.Head, d.Chain.Head) {
		v.fail(CheckChainHead, "", "artefact chain differs from the document chain")
	}
}

// noticeHashes checks every text hashes to its claim and every event's reference is present. [STO-7]
func (v *verifier) noticeHashes() {
	byRef := map[consent.NoticeRef]NoticeText{}
	for _, n := range v.d.Notices {
		if !notice.IsNormalised(n.Text) || notice.HashText(n.Text) != n.Hash {
			v.fail(CheckNoticeHash, "", "notice %s version %d (%s) does not hash to %s", n.ID, n.Version, n.Language, n.Hash)
		}
		byRef[consent.NoticeRef{ID: n.ID, Version: n.Version, Language: n.Language, Hash: n.Hash, PrivacyPolicyHash: n.PrivacyPolicyHash}] = n
	}
	for _, ev := range v.d.Events {
		if ev.Notice == nil {
			continue
		}
		ref := *ev.Notice
		if _, ok := byRef[ref]; ok {
			continue
		}
		ref.PrivacyPolicyHash = ""
		if n, ok := byRef[ref]; ok && ev.Notice.PrivacyPolicyHash == "" && n.PrivacyPolicyHash != "" {
			continue
		}
		v.fail(CheckNoticeHash, ev.ID, "event references notice %s version %d (%s) %s, which the document does not carry", ev.Notice.ID, ev.Notice.Version, ev.Notice.Language, ev.Notice.Hash)
	}
}

// artefact replays the chain through consent.Project and derives the artefact again with
// engine.Derive, then compares it with the one exported. [design section 11, ADR-0001]
// artefactSignature checks the artefact's own detached signature, the one a downstream system
// holds without the export. [STO-4]
func (v *verifier) artefactSignature(keys *sign.Set) {
	unsigned := v.d.Artefact
	unsigned.Signature = ""
	payload, err := jcs.Marshal(unsigned)
	if err != nil {
		v.fail(CheckArtefactSig, "", "canonicalise: %v", err)
		return
	}
	if err := keys.Verify(v.d.Artefact.Signature, payload, v.d.Artefact.AsOf); err != nil {
		v.fail(CheckArtefactSig, "", "%v", err)
	}
}

// derivation replays the events and compares the result with the exported artefact.
func (v *verifier) derivation() {
	d := v.d
	if !d.Artefact.AsOf.Equal(d.ExportedAt) {
		v.fail(CheckDerivation, "", "artefact as_of %s is not exported_at %s", d.Artefact.AsOf.Format(time.RFC3339Nano), d.ExportedAt.Format(time.RFC3339Nano))
	}
	versions := versionsOf(d)
	cur, ok := versionAt(versions, d.Artefact.ConfigVersion)
	if !ok {
		v.fail(CheckDerivation, "", "config version %d is not in the document", d.Artefact.ConfigVersion)
		return
	}
	p, rows := replay(d, versions)
	got := engine.Derive(p, rows, cur, config.NewHistoryFrom(versions...), d.Artefact.AsOf)
	if got.ChildOrWard != d.Artefact.ChildOrWard {
		v.fail(CheckDerivation, "", "child_or_ward replays as %v", got.ChildOrWard)
	}
	for id, want := range d.Artefact.Purposes {
		have, ok := got.Purposes[id]
		if !ok {
			v.fail(CheckDerivation, "", "purpose %s is in the artefact but not in the replay", id)
			continue
		}
		if diff := purposeDiff(have, want); diff != "" {
			v.fail(CheckDerivation, "", "purpose %s: %s", id, diff)
		}
	}
	for id := range got.Purposes {
		if _, ok := d.Artefact.Purposes[id]; !ok {
			v.fail(CheckDerivation, "", "purpose %s is in the replay but not in the artefact", id)
		}
	}
}

// versionsOf rebuilds config versions from the refs: enough for Derive and the history.
func versionsOf(d *Document) []config.Version {
	out := make([]config.Version, 0, len(d.ConfigVersions))
	for _, ref := range d.ConfigVersions {
		f := config.File{Fiduciary: consent.Fiduciary{ID: d.Fiduciary.ID, Name: d.Fiduciary.Name}, Policy: ref.Policy}
		ids := make([]consent.ID, 0, len(ref.Purposes))
		for id := range ref.Purposes {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, id := range ids {
			f.Purposes = append(f.Purposes, ref.Purposes[id])
		}
		out = append(out, config.Version{Number: ref.Version, Hash: ref.Hash, PublishedAt: ref.PublishedAt, Bundle: config.Bundle{File: f}})
	}
	return out
}

func versionAt(versions []config.Version, n int) (*config.Version, bool) {
	for i := range versions {
		if versions[i].Number == n {
			return &versions[i], true
		}
	}
	return nil, false
}

// replay folds the events into the principal row and the consent rows the engine would hold.
func replay(d *Document, versions []config.Version) (*consent.Principal, []consent.Consent) {
	p := &consent.Principal{ID: d.Principal, N: d.Chain.N, Head: d.Chain.Head}
	rows := map[consent.ID]*consent.Consent{}
	for i := range d.Events {
		ev := &d.Events[i]
		cfg, _ := versionAt(versions, ev.ConfigVersion)
		var pol consent.Policy
		if cfg != nil {
			pol = cfg.Bundle.File.Policy
		}
		switch {
		case ev.Type.IsConsent():
			row := consent.Project(rows[ev.Purpose], ev, validityAt(versions, ev.Purpose, ev.PurposeVersion), pol)
			rows[ev.Purpose] = &row
			if ev.ChildOrWard != nil {
				p.ChildOrWard = *ev.ChildOrWard
			}
			if ev.Notice != nil {
				p.Lang = ev.Notice.Language
			}
		case ev.Type == consent.Expired || ev.Type == consent.Superseded:
			if prev := rows[ev.Purpose]; prev != nil {
				row := consent.Project(prev, ev, consent.Validity{}, pol)
				rows[ev.Purpose] = &row
			}
		case ev.Type == consent.NoticeSent && ev.Notice != nil:
			p.Lang = ev.Notice.Language
			for _, row := range rows {
				if row.NoticePending && covered(d.Notices, *ev.Notice, row.Purpose) {
					row.NoticePending = false
				}
			}
		}
	}
	out := make([]consent.Consent, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	return p, out
}

func validityAt(versions []config.Version, purpose consent.ID, version int) consent.Validity {
	for i := range versions {
		if p, ok := versions[i].Bundle.File.Purpose(purpose); ok && p.Version == version {
			return p.Validity
		}
	}
	return consent.Validity{}
}

func covered(notices []NoticeText, ref consent.NoticeRef, purpose consent.ID) bool {
	for _, n := range notices {
		if n.ID == ref.ID && n.Version == ref.Version {
			_, ok := n.Purposes[purpose]
			return ok
		}
	}
	return false
}

// purposeDiff names the first field on which the replayed entry differs from the exported one.
func purposeDiff(have, want engine.ArtefactPurpose) string {
	switch {
	case have.State != want.State:
		return fmt.Sprintf("state replays as %s, artefact says %s", have.State, want.State)
	case have.Valid != want.Valid || have.Basis != want.Basis || have.Reason != want.Reason:
		return fmt.Sprintf("validity replays as %v/%s/%s, artefact says %v/%s/%s", have.Valid, have.Basis, have.Reason, want.Valid, want.Basis, want.Reason)
	case !sameTime(have.Until, want.Until):
		return "until differs"
	case have.LegalBasis != want.LegalBasis || have.Clause != want.Clause:
		return "legal basis differs"
	case have.Label != want.Label:
		return "label differs"
	case have.PurposeVersion != want.PurposeVersion:
		return fmt.Sprintf("purpose_version replays as %d, artefact says %d", have.PurposeVersion, want.PurposeVersion)
	case !sameNotice(have.Notice, want.Notice):
		return "notice differs"
	case !sameTime(have.Since, want.Since) || !sameTime(have.Expires, want.Expires) || !sameTime(have.GraceEnds, want.GraceEnds) || !sameTime(have.ReaskAfter, want.ReaskAfter):
		return "dates differ"
	case have.Channel != want.Channel || have.StaleNotice != want.StaleNotice || have.NoticePending != want.NoticePending:
		return "channel or flags differ"
	case have.ContinuesAfterWithdrawal != want.ContinuesAfterWithdrawal:
		return "continues_after_withdrawal differs"
	}
	return ""
}

func sameTime(a, b *time.Time) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && a.Equal(*b))
}

func sameNotice(a, b *consent.NoticeRef) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
