package engine

import (
	"fmt"
	"maps"
	"slices"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/notice"
	"github.com/lattiq/consent/backend/internal/store"
)

// NoticeView is the response of GET /v1/notices/{id}: the text a screen shows and hashes, the
// purposes it covers and the policy and languages a screen needs to render itself. [CAP-1, design section 10]
type NoticeView struct {
	ID                  consent.ID          `json:"id"`
	Version             int                 `json:"version"`
	Language            consent.Language    `json:"language"`
	Languages           []consent.Language  `json:"languages"`
	Hash                consent.Hash        `json:"hash"`
	PrivacyPolicyHash   consent.Hash        `json:"privacy_policy_hash,omitempty"`
	Text                string              `json:"text"`
	DisplayPlaceholders []string            `json:"display_placeholders"`
	Purposes            []NoticePurpose     `json:"purposes"`
	Links               consent.NoticeLinks `json:"links"`
	Policy              NoticePolicy        `json:"policy"`
	Current             bool                `json:"current"`
}

// NoticePurpose is one purpose of a notice at the version the notice pins, in the notice language.
type NoticePurpose struct {
	ID          consent.ID         `json:"id"`
	Version     int                `json:"version"`
	Mandatory   bool               `json:"mandatory"`
	LegalBasis  consent.LegalBasis `json:"legal_basis"`
	Label       string             `json:"label"`
	Description string             `json:"description"`
	DataItems   []string           `json:"data_items"`
}

// NoticePolicy is the part of the policy in force that changes what a screen may show.
type NoticePolicy struct {
	PreselectOptional       bool `json:"preselect_optional"`
	ExplicitAcceptMandatory bool `json:"explicit_accept_mandatory"`
}

// RenderNotice returns notice id in lang; version 0 means the current version. store.ErrNotFound
// when the notice, version or language is not published.
func (e *Engine) RenderNotice(id consent.ID, lang consent.Language, version int) (*NoticeView, error) {
	cur, err := e.current()
	if err != nil {
		return nil, err
	}
	n, ok := e.Config.Notice(id, version)
	if !ok {
		return nil, store.ErrNotFound
	}
	r, ok := n.Texts[lang]
	if !ok {
		return nil, store.ErrNotFound
	}
	pol := cur.Bundle.File.Policy
	placeholders := notice.DisplayPlaceholdersIn(r.Text)
	if placeholders == nil {
		placeholders = []string{}
	}
	view := &NoticeView{
		ID:                  n.ID,
		Version:             n.Version,
		Language:            lang,
		Languages:           slices.Sorted(maps.Keys(n.Texts)),
		Hash:                r.Hash,
		PrivacyPolicyHash:   r.PrivacyPolicyHash,
		Text:                r.Text,
		DisplayPlaceholders: placeholders,
		Links:               n.Links,
		Policy:              NoticePolicy{PreselectOptional: pol.PreselectOptional, ExplicitAcceptMandatory: pol.ExplicitAcceptMandatory},
		Current:             e.Config.IsCurrentNotice(n.ID, n.Version),
	}
	labels := cur.Bundle.File.DataItemLabels()
	for _, pid := range n.PurposeOrder {
		p, ok := e.Config.PurposeAt(pid, n.Purposes[pid])
		if !ok {
			return nil, fmt.Errorf("engine: notice %s version %d pins unknown purpose %s", n.ID, n.Version, pid)
		}
		items := make([]string, len(p.DataItems))
		for i, d := range p.DataItems {
			items[i] = labels[d].In(lang)
		}
		view.Purposes = append(view.Purposes, NoticePurpose{ID: p.ID, Version: p.Version, Mandatory: p.Mandatory, LegalBasis: p.LegalBasis,
			Label: p.Label.In(lang), Description: p.Description.In(lang), DataItems: items})
	}
	return view, nil
}
