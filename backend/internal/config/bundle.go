package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/jcs"
)

// bundleDoc is the wire shape of a bundle: the POST /config/versions body without
// previous_version, and the config_versions.bundle column. [design section 9]
type bundleDoc struct {
	Config   File                                                            `json:"config"`
	Notices  map[consent.ID]map[string]map[consent.Language]consent.Rendered `json:"notices"`
	Messages map[consent.Language]map[string]map[consent.ID]string           `json:"messages"`
}

// MarshalJSON writes {config, notices, messages}; notice versions become object keys.
func (b Bundle) MarshalJSON() ([]byte, error) {
	d := bundleDoc{Config: b.File, Notices: map[consent.ID]map[string]map[consent.Language]consent.Rendered{}, Messages: b.Messages}
	for id, versions := range b.Notices {
		d.Notices[id] = map[string]map[consent.Language]consent.Rendered{}
		for v, texts := range versions {
			d.Notices[id][strconv.Itoa(v)] = texts
		}
	}
	if d.Messages == nil {
		d.Messages = map[consent.Language]map[string]map[consent.ID]string{}
	}
	return json.Marshal(d)
}

// UnmarshalJSON reads the wire shape.
func (b *Bundle) UnmarshalJSON(data []byte) error {
	var d bundleDoc
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	out := Bundle{File: d.Config, Notices: map[consent.ID]map[int]map[consent.Language]consent.Rendered{}, Messages: d.Messages}
	for id, versions := range d.Notices {
		out.Notices[id] = map[int]map[consent.Language]consent.Rendered{}
		for key, texts := range versions {
			v, err := strconv.Atoi(key)
			if err != nil {
				return err
			}
			out.Notices[id][v] = texts
		}
	}
	*b = out
	return nil
}

// HashBundle returns sha256 over jcs.Marshal of the bundle.
func HashBundle(b *Bundle) (consent.Hash, error) {
	canon, err := jcs.Marshal(b)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return consent.Hash("sha256:" + hex.EncodeToString(sum[:])), nil
}

// Rendered returns the published text of a notice version in a language.
func (b *Bundle) Rendered(id consent.ID, version int, lang consent.Language) (consent.Rendered, bool) {
	r, ok := b.Notices[id][version][lang]
	return r, ok
}

// MessageText returns the published message for a language, template and purpose together with
// the language it is in, falling back to English when the language was not rendered.
// [design section 14]
func (b *Bundle) MessageText(lang consent.Language, template string, purpose consent.ID) (string, consent.Language, bool) {
	if t, ok := b.Messages[lang][template][purpose]; ok {
		return t, lang, true
	}
	t, ok := b.Messages[consent.English][template][purpose]
	return t, consent.English, ok
}

// Purpose returns the purpose with id in this bundle's file.
func (f *File) Purpose(id consent.ID) (*consent.Purpose, bool) {
	for i := range f.Purposes {
		if f.Purposes[i].ID == id {
			return &f.Purposes[i], true
		}
	}
	return nil, false
}

// Notice returns the notice with id in this file.
func (f *File) Notice(id consent.ID) (*NoticeFile, bool) {
	for i := range f.Notices {
		if f.Notices[i].ID == id {
			return &f.Notices[i], true
		}
	}
	return nil, false
}

// PurposesByID indexes the file's purposes.
func (f *File) PurposesByID() map[consent.ID]consent.Purpose {
	m := make(map[consent.ID]consent.Purpose, len(f.Purposes))
	for _, p := range f.Purposes {
		m[p.ID] = p
	}
	return m
}

// DataItemLabels indexes the file's data item labels.
func (f *File) DataItemLabels() map[consent.ID]consent.Text {
	m := make(map[consent.ID]consent.Text, len(f.DataItems))
	for _, d := range f.DataItems {
		m[d.ID] = d.Label
	}
	return m
}

// SystemIDs lists the file's systems.
func (f *File) SystemIDs() []consent.ID {
	ids := make([]consent.ID, 0, len(f.Systems))
	for _, s := range f.Systems {
		ids = append(ids, s.ID)
	}
	return ids
}

// MessageLink is the link every message for purpose carries: the withdraw link of the latest
// notice version covering it, else fiduciary.rights_link. [design section 14]
func (f *File) MessageLink(purpose consent.ID) string {
	var latest *NoticeFile
	for i := range f.Notices {
		n := &f.Notices[i]
		if n.Covers(purpose) && (latest == nil || n.Version > latest.Version) {
			latest = n
		}
	}
	if latest != nil {
		return latest.Links.Withdraw
	}
	return f.Fiduciary.RightsLink
}
