package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/schema"
)

// compiled is the embedded config schema; a schema that does not compile is a build error, found by the package tests.
var compiled = mustCompile()

func mustCompile() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema.Config))
	if err != nil {
		panic(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	const name = "config.schema.json"
	if err := c.AddResource(name, doc); err != nil {
		panic(err)
	}
	return c.MustCompile(name)
}

// Validate checks f against the schema, the DPDPA defaults and prev (nil for a first publish),
// and returns every finding rather than the first. Rendered texts are checked by ValidateBundle,
// which has them. [design section 9]
func Validate(f *File, prev *Version) []Finding {
	v := &validator{}
	v.schema(f)
	if f.decodeErr != nil {
		if len(v.findings) == 0 {
			v.add("", "%v", f.decodeErr)
		}
		return v.findings
	}
	v.references(f)
	v.languages(f)
	v.notices(f)
	if prev != nil {
		v.versions(f, &prev.Bundle.File)
	}
	return v.findings
}

type validator struct {
	findings []Finding
}

func (v *validator) add(path, format string, args ...any) {
	v.findings = append(v.findings, Finding{Path: path, Message: fmt.Sprintf(format, args...)})
}

// schema validates the file re-encoded in schema shape, or the document as loaded when it
// could not be decoded, so the findings point at the author's own paths.
func (v *validator) schema(f *File) {
	raw := f.raw
	if f.decodeErr == nil {
		raw, _ = json.Marshal(f)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		v.add("", "not JSON: %v", err)
		return
	}
	err = compiled.Validate(doc)
	if err == nil {
		return
	}
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) {
		v.add("", "%v", err)
		return
	}
	for _, u := range flatten(ve.BasicOutput()) {
		v.add(u.InstanceLocation, "%s", u.Error.String())
	}
}

func flatten(u *jsonschema.OutputUnit) []jsonschema.OutputUnit {
	var leaves []jsonschema.OutputUnit
	var walk func(jsonschema.OutputUnit)
	walk = func(u jsonschema.OutputUnit) {
		if u.Error != nil && len(u.Errors) == 0 {
			leaves = append(leaves, u)
		}
		for _, c := range u.Errors {
			walk(c)
		}
	}
	walk(*u)
	return leaves
}

// references checks ids are unique and every reference resolves.
func (v *validator) references(f *File) {
	pol := f.Policy
	if err := pol.CompilePrincipalPattern(); err != nil {
		v.add("/policy/principal_id_pattern", "not a valid RE2 expression: %v", err)
	}
	items, systems := v.catalogue(f)
	if f.Messages != nil && !systems[f.Messages.System] {
		v.add("/messages/system", "unknown system %s", f.Messages.System)
	}
	v.purposeReferences(f, items, systems)
	v.noticeReferences(f)
}

// catalogue checks data item, system and channel ids are unique and returns the item and system sets.
func (v *validator) catalogue(f *File) (items, systems map[consent.ID]bool) {
	items, systems = map[consent.ID]bool{}, map[consent.ID]bool{}
	for i, d := range f.DataItems {
		if items[d.ID] {
			v.add(fmt.Sprintf("/data_items/%d/id", i), "duplicate data item %s", d.ID)
		}
		items[d.ID] = true
	}
	for i, s := range f.Systems {
		if systems[s.ID] {
			v.add(fmt.Sprintf("/systems/%d/id", i), "duplicate system %s", s.ID)
		}
		systems[s.ID] = true
	}
	for i, c := range f.Channels {
		path := fmt.Sprintf("/channels/%d", i)
		if slices.ContainsFunc(Defaults.Channels, func(d consent.Channel) bool { return consent.ID(d) == c }) {
			v.add(path, "channel %s is a default and need not be listed", c)
		}
		if slices.Contains(f.Channels[:i], c) {
			v.add(path, "duplicate channel %s", c)
		}
	}
	return items, systems
}

// purposeReferences checks purpose ids are unique, data items and systems resolve and a
// legitimate-use purpose names its s.7 clause.
func (v *validator) purposeReferences(f *File, items, systems map[consent.ID]bool) {
	seen := map[consent.ID]bool{}
	for i, p := range f.Purposes {
		path := fmt.Sprintf("/purposes/%d", i)
		if seen[p.ID] {
			v.add(path+"/id", "duplicate purpose %s", p.ID)
		}
		seen[p.ID] = true
		for j, d := range p.DataItems {
			if !items[d] {
				v.add(fmt.Sprintf("%s/data_items/%d", path, j), "unknown data item %s", d)
			}
		}
		for j, s := range p.Systems {
			if !systems[s] {
				v.add(fmt.Sprintf("%s/systems/%d", path, j), "unknown system %s", s)
			}
		}
		if p.LegalBasis == consent.BasisLegitimateUse && p.Clause == "" {
			v.add(path+"/clause", "legitimate_use requires the s.7 clause relied on")
		}
	}
}

// noticeReferences checks every purpose a notice lists exists and is not retired.
func (v *validator) noticeReferences(f *File) {
	for i, n := range f.Notices {
		for j, id := range n.Purposes {
			path := fmt.Sprintf("/notices/%d/purposes/%d", i, j)
			p, ok := f.Purpose(id)
			switch {
			case !ok:
				v.add(path, "unknown purpose %s", id)
			case p.Retired:
				v.add(path, "purpose %s is retired and cannot be noticed", id)
			}
		}
	}
}

// languages checks every text a notice renders exists in every language the notice provides. [DEF-5]
func (v *validator) languages(f *File) {
	labels := f.DataItemLabels()
	for i, n := range f.Notices {
		langs := make([]consent.Language, 0, len(n.Text))
		for lang := range n.Text {
			langs = append(langs, lang)
		}
		sort.Slice(langs, func(a, b int) bool { return langs[a] < langs[b] })
		for _, lang := range langs {
			path := fmt.Sprintf("/notices/%d/text/%s", i, lang)
			for _, id := range n.Purposes {
				p, ok := f.Purpose(id)
				if !ok {
					continue
				}
				if _, ok := p.Label[lang]; !ok {
					v.add(path, "purpose %s has no label in %s", id, lang)
				}
				if _, ok := p.Description[lang]; !ok {
					v.add(path, "purpose %s has no description in %s", id, lang)
				}
				for _, d := range p.DataItems {
					if _, ok := labels[d][lang]; !ok {
						v.add(path, "data item %s has no label in %s", d, lang)
					}
				}
			}
			if _, ok := n.VerificationMethods[lang]; len(n.VerificationMethods) > 0 && !ok {
				v.add(fmt.Sprintf("/notices/%d/verification_methods", i), "verification method missing in %s", lang)
			}
		}
		for lang := range n.PrivacyPolicy {
			if _, ok := n.Text[lang]; !ok {
				v.add(fmt.Sprintf("/notices/%d/privacy_policy/%s", i, lang), "privacy policy in a language the notice does not provide")
			}
		}
	}
}

// notices checks notice ids are unique and every consent purpose has a message link. [design sections 9 and 14]
func (v *validator) notices(f *File) {
	seen := map[consent.ID]bool{}
	for i, n := range f.Notices {
		if seen[n.ID] {
			v.add(fmt.Sprintf("/notices/%d/id", i), "duplicate notice %s", n.ID)
		}
		seen[n.ID] = true
	}
	for _, p := range f.Purposes {
		if p.LegalBasis == consent.BasisConsent && !p.Retired && f.MessageLink(p.ID) == "" {
			v.add("/fiduciary/rights_link", "required: consent purpose %s is covered by no notice, so its messages need a link", p.ID)
		}
	}
}

// versions applies the declared-version rules against the previous published file. [DEF-7, DEF-8, DEF-9, ADR-0006]
func (v *validator) versions(f, prev *File) {
	for _, old := range prev.Purposes {
		if _, ok := f.Purpose(old.ID); !ok {
			v.add("/purposes", "purpose %s was published at version %d and cannot be removed; retire it", old.ID, old.Version)
		}
	}
	for i, p := range f.Purposes {
		old, ok := prev.Purpose(p.ID)
		if !ok {
			continue
		}
		path := fmt.Sprintf("/purposes/%d", i)
		if old.Retired && !p.Retired {
			v.add(path+"/status", "purpose was retired at version %d and cannot be un-retired", old.Version)
		}
		changed, reconsent := purposeDiff(old, &p)
		switch {
		case len(changed) == 0 && p.Version != old.Version:
			v.add(path+"/version", "fields unchanged since version %d; version must stay %d", old.Version, old.Version)
		case len(changed) == 0 && p.NeedsReconsent != old.NeedsReconsent:
			v.add(path+"/needs_reconsent", "fields unchanged since version %d; needs_reconsent must stay %v", old.Version, old.NeedsReconsent)
		case len(changed) > 0 && old.Retired:
			v.add(path+"/version", "purpose is retired and keeps version %d; %s may not change", old.Version, strings.Join(changed, ", "))
		case len(changed) > 0 && p.Version <= old.Version:
			v.add(path+"/version", "%s changed since version %d; version must increase%s", strings.Join(changed, ", "), old.Version, reconsentNote(reconsent))
		case len(reconsent) > 0 && !p.NeedsReconsent:
			v.add(path+"/needs_reconsent", "%s changed since version %d; needs_reconsent must be true", strings.Join(reconsent, ", "), old.Version)
		}
	}
	for i, n := range f.Notices {
		old, ok := prev.Notice(n.ID)
		if !ok {
			continue
		}
		path := fmt.Sprintf("/notices/%d/version", i)
		changed := noticeDiff(old, prev, &n, f)
		switch {
		case len(changed) == 0 && n.Version != old.Version:
			v.add(path, "notice unchanged since version %d; version must stay %d (rendered text is compared at publish)", old.Version, old.Version)
		case len(changed) > 0 && n.Version <= old.Version:
			v.add(path, "%s changed since version %d; version must increase", strings.Join(changed, ", "), old.Version)
		}
	}
}

func reconsentNote(reconsent []string) string {
	if len(reconsent) == 0 {
		return ""
	}
	return " and needs_reconsent must be true"
}

// purposeDiff names the fields that force a version bump and, among them, those that force re-consent. [DEF-8]
func purposeDiff(old, p *consent.Purpose) (changed, reconsent []string) {
	if !sameSet(old.DataItems, p.DataItems) {
		reconsent = append(reconsent, "data_items")
	}
	if old.LegalBasis != p.LegalBasis {
		reconsent = append(reconsent, "legal_basis")
	}
	if old.Clause != p.Clause {
		reconsent = append(reconsent, "clause")
	}
	changed = append(changed, reconsent...)
	if old.Mandatory != p.Mandatory {
		changed = append(changed, "mandatory")
	}
	if old.Validity != p.Validity {
		changed = append(changed, "validity")
	}
	if old.ChildBarred != p.ChildBarred {
		changed = append(changed, "child_barred")
	}
	if !reflect.DeepEqual(old.ContinuesAfterWithdrawal, p.ContinuesAfterWithdrawal) {
		changed = append(changed, "continues_after_withdrawal")
	}
	return changed, reconsent
}

// noticeDiff names what changed between two notice declarations apart from the rendered text.
func noticeDiff(old *NoticeFile, oldFile *File, n *NoticeFile, f *File) []string {
	var changed []string
	if !reflect.DeepEqual(old.Purposes, n.Purposes) {
		changed = append(changed, "purposes")
	} else if pinned(old, oldFile) != pinned(n, f) {
		changed = append(changed, "purpose versions")
	}
	if !reflect.DeepEqual(old.VerificationMethods, n.VerificationMethods) {
		changed = append(changed, "verification_methods")
	}
	if old.Links != n.Links {
		changed = append(changed, "links")
	}
	return changed
}

// pinned renders the purpose versions a notice pins as one comparable string.
func pinned(n *NoticeFile, f *File) string {
	var b strings.Builder
	for _, id := range n.Purposes {
		if p, ok := f.Purpose(id); ok {
			fmt.Fprintf(&b, "%s@%d;", id, p.Version)
		}
	}
	return b.String()
}

func sameSet(a, b []consent.ID) bool {
	if len(a) != len(b) {
		return false
	}
	set := map[consent.ID]bool{}
	for _, x := range a {
		set[x] = true
	}
	for _, x := range b {
		if !set[x] {
			return false
		}
	}
	return true
}
