// Package config loads the fiduciary's config file, validates it against the
// previous published version and the DPDPA defaults, renders notices and
// messages into an immutable bundle, and keeps the in-memory history every
// instance derives state from. [DEF-7, DEF-8, design section 9]
package config

import (
	"context"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
)

// File is the config as authored (YAML or JSON), before rendering. Its JSON form is the
// schema shape (schema/config.schema.json), which is also how it travels inside a bundle.
type File struct {
	Fiduciary consent.Fiduciary
	Policy    consent.Policy
	Channels  []consent.ID
	Messages  *struct{ System consent.ID }
	DataItems []DataItem
	Systems   []System
	Purposes  []consent.Purpose
	Notices   []NoticeFile

	raw       []byte // the document as loaded, for schema findings with exact paths
	decodeErr error  // why the document could not be decoded into the fields above
}

// DataItem is a catalogue entry. [DEF-1]
type DataItem struct {
	ID    consent.ID   `json:"id"`
	Label consent.Text `json:"label"`
}

// System is a downstream or submitting system. [DEF-6]
type System struct {
	ID    consent.ID `json:"id"`
	Label string     `json:"label"`
}

// NoticeFile is a notice as authored: text by path, not yet rendered.
type NoticeFile struct {
	ID                  consent.ID
	Version             int
	Purposes            []consent.ID
	Text                map[consent.Language]string // path relative to the config file
	PrivacyPolicy       map[consent.Language]string
	VerificationMethods consent.Text // rendered into {{verification_method}} at publish [CAP-4]
	Links               consent.NoticeLinks
}

// Covers reports whether the notice lists purpose.
func (n *NoticeFile) Covers(purpose consent.ID) bool {
	for _, p := range n.Purposes {
		if p == purpose {
			return true
		}
	}
	return false
}

// Bundle is what is published: the file plus every rendered text. Immutable once stored.
// Messages are rendered per language, template and purpose at publish; only
// {{expiry_date}} remains for the engine to fill. [ADR-0006]
type Bundle struct {
	File     File
	Notices  map[consent.ID]map[int]map[consent.Language]consent.Rendered // id -> version -> lang
	Messages map[consent.Language]map[string]map[consent.ID]string        // lang -> template -> purpose -> text
}

// Version is a published bundle with its metadata.
type Version struct {
	Number      int
	Hash        consent.Hash
	PublishedAt time.Time
	PublishedBy string
	Bundle      Bundle
}

// Finding is one validation error with a JSON pointer into the file.
type Finding struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Source yields config versions; implemented by the store.
type Source interface {
	Versions(ctx context.Context) ([]Version, error)
	Watch(ctx context.Context) (<-chan struct{}, error) // fires on NOTIFY config; closed once ctx ends and the watch has stopped
}
