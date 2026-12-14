package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/lattiq/consent/backend/internal/consent"
)

// fileDoc is the schema shape of a config file (schema/config.schema.json). File converts to
// and from it, so one decoder serves YAML files, JSON files and bundles.
type fileDoc struct {
	Fiduciary fiduciaryDoc `json:"fiduciary"`
	Policy    policyDoc    `json:"policy"`
	Channels  []consent.ID `json:"channels,omitempty"`
	Messages  *messagesDoc `json:"messages,omitempty"`
	DataItems []DataItem   `json:"data_items"`
	Systems   []System     `json:"systems"`
	Purposes  []purposeDoc `json:"purposes"`
	Notices   []noticeDoc  `json:"notices"`
}

type fiduciaryDoc struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	RightsLink string     `json:"rights_link,omitempty"`
	Contact    contactDoc `json:"contact"`
}

type contactDoc struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type policyDoc struct {
	Defaults                string                    `json:"defaults"`
	PreselectOptional       *bool                     `json:"preselect_optional,omitempty"`
	ExplicitAcceptMandatory *bool                     `json:"explicit_accept_mandatory,omitempty"`
	OldNoticeCapture        *consent.OldNoticeCapture `json:"old_notice_capture,omitempty"`
	MappedSystemsOnly       *bool                     `json:"mapped_systems_only,omitempty"`
	ReaskAfterDeclineDays   *int                      `json:"reask_after_decline_days,omitempty"`
	SupersededGraceDays     *int                      `json:"superseded_grace_days,omitempty"`
	ExpiryReminderDays      *int                      `json:"expiry_reminder_days,omitempty"`
	PrincipalIDPattern      *string                   `json:"principal_id_pattern,omitempty"`
}

type messagesDoc struct {
	System consent.ID `json:"system"`
}

type purposeDoc struct {
	ID                       consent.ID         `json:"id"`
	Version                  int                `json:"version"`
	Label                    consent.Text       `json:"label"`
	Description              consent.Text       `json:"description"`
	DataItems                []consent.ID       `json:"data_items"`
	LegalBasis               consent.LegalBasis `json:"legal_basis"`
	Clause                   string             `json:"clause,omitempty"`
	Mandatory                bool               `json:"mandatory"`
	Validity                 *string            `json:"validity"`
	ChildBarred              *bool              `json:"child_barred,omitempty"`
	Category                 consent.Category   `json:"category,omitempty"`
	ContinuesAfterWithdrawal consent.Text       `json:"continues_after_withdrawal"`
	Systems                  []consent.ID       `json:"systems"`
	NeedsReconsent           bool               `json:"needs_reconsent"`
	Status                   string             `json:"status"`
	ExpiryReminderDays       *int               `json:"expiry_reminder_days,omitempty"`
}

type noticeDoc struct {
	ID                  consent.ID                  `json:"id"`
	Version             int                         `json:"version"`
	Purposes            []consent.ID                `json:"purposes"`
	Text                map[consent.Language]string `json:"text"`
	PrivacyPolicy       map[consent.Language]string `json:"privacy_policy,omitempty"`
	VerificationMethods consent.Text                `json:"verification_methods,omitempty"`
	Links               consent.NoticeLinks         `json:"links"`
}

// Load reads and decodes a config file. It does not validate: a document that parses as YAML
// or JSON but does not fit the schema loads with empty fields, and Validate reports why with
// paths. Policy settings the author omitted take the DPDPA defaults. [design section 9]
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".json" {
		if data, err = yaml.YAMLToJSON(data); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	var f File
	if err := f.UnmarshalJSON(data); err != nil {
		if !json.Valid(data) {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		f.raw, f.decodeErr = data, err
	}
	return &f, nil
}

// MarshalJSON writes the schema shape. Every policy setting is written explicitly, so a bundle
// records the values in force rather than the author's omissions.
func (f File) MarshalJSON() ([]byte, error) {
	return json.Marshal(f.doc())
}

// UnmarshalJSON reads the schema shape and applies the defaults (policy, child_barred by category).
func (f *File) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var d fileDoc
	if err := dec.Decode(&d); err != nil {
		return err
	}
	file, err := d.file()
	if err != nil {
		return err
	}
	file.raw = data
	*f = file
	return nil
}

func (f File) doc() fileDoc {
	pol := f.Policy
	d := fileDoc{
		Fiduciary: fiduciaryDoc{ID: f.Fiduciary.ID, Name: f.Fiduciary.Name, RightsLink: f.Fiduciary.RightsLink,
			Contact: contactDoc{Name: f.Fiduciary.ContactName, Email: f.Fiduciary.ContactEmail}},
		Policy: policyDoc{Defaults: DefaultsName, PreselectOptional: &pol.PreselectOptional, ExplicitAcceptMandatory: &pol.ExplicitAcceptMandatory,
			OldNoticeCapture: &pol.OldNoticeCapture, MappedSystemsOnly: &pol.MappedSystemsOnly, ReaskAfterDeclineDays: &pol.ReaskAfterDeclineDays,
			SupersededGraceDays: &pol.SupersededGraceDays, ExpiryReminderDays: &pol.ExpiryReminderDays},
		Channels:  f.Channels,
		DataItems: f.DataItems,
		Systems:   f.Systems,
	}
	if pol.PrincipalIDPattern != "" {
		d.Policy.PrincipalIDPattern = &pol.PrincipalIDPattern
	}
	if f.Messages != nil {
		d.Messages = &messagesDoc{System: f.Messages.System}
	}
	for _, p := range f.Purposes {
		pd := purposeDoc{ID: p.ID, Version: p.Version, Label: p.Label, Description: p.Description, DataItems: p.DataItems,
			LegalBasis: p.LegalBasis, Clause: p.Clause, Mandatory: p.Mandatory, ChildBarred: &p.ChildBarred, Category: p.Category,
			ContinuesAfterWithdrawal: p.ContinuesAfterWithdrawal, Systems: p.Systems, NeedsReconsent: p.NeedsReconsent,
			Status: statusLive, ExpiryReminderDays: p.ExpiryReminderDays}
		if v := p.Validity.String(); v != "" {
			pd.Validity = &v
		}
		if p.Retired {
			pd.Status = statusRetired
		}
		d.Purposes = append(d.Purposes, pd)
	}
	for _, n := range f.Notices {
		d.Notices = append(d.Notices, noticeDoc(n))
	}
	return d
}

const (
	statusLive    = "live"
	statusRetired = "retired"
)

func (d fileDoc) file() (File, error) {
	f := File{
		Fiduciary: consent.Fiduciary{ID: d.Fiduciary.ID, Name: d.Fiduciary.Name, RightsLink: d.Fiduciary.RightsLink,
			ContactName: d.Fiduciary.Contact.Name, ContactEmail: d.Fiduciary.Contact.Email},
		Policy:    d.Policy.policy(),
		Channels:  d.Channels,
		DataItems: d.DataItems,
		Systems:   d.Systems,
	}
	if d.Messages != nil {
		f.Messages = &struct{ System consent.ID }{d.Messages.System}
	}
	for i, pd := range d.Purposes {
		p, err := pd.purpose()
		if err != nil {
			return File{}, fmt.Errorf("purposes[%d]: %w", i, err)
		}
		f.Purposes = append(f.Purposes, p)
	}
	for _, nd := range d.Notices {
		f.Notices = append(f.Notices, NoticeFile(nd))
	}
	return f, nil
}

func (d policyDoc) policy() consent.Policy {
	p := Defaults.Policy
	set(&p.PreselectOptional, d.PreselectOptional)
	set(&p.ExplicitAcceptMandatory, d.ExplicitAcceptMandatory)
	set(&p.OldNoticeCapture, d.OldNoticeCapture)
	set(&p.MappedSystemsOnly, d.MappedSystemsOnly)
	set(&p.ReaskAfterDeclineDays, d.ReaskAfterDeclineDays)
	set(&p.SupersededGraceDays, d.SupersededGraceDays)
	set(&p.ExpiryReminderDays, d.ExpiryReminderDays)
	set(&p.PrincipalIDPattern, d.PrincipalIDPattern)
	_ = p.CompilePrincipalPattern() // an invalid pattern is reported by Validate; until then it refuses every id
	return p
}

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

func (pd purposeDoc) purpose() (consent.Purpose, error) {
	p := consent.Purpose{ID: pd.ID, Version: pd.Version, Label: pd.Label, Description: pd.Description, DataItems: pd.DataItems,
		LegalBasis: pd.LegalBasis, Clause: pd.Clause, Mandatory: pd.Mandatory, Category: pd.Category,
		ContinuesAfterWithdrawal: pd.ContinuesAfterWithdrawal, Systems: pd.Systems, NeedsReconsent: pd.NeedsReconsent,
		Retired: pd.Status == statusRetired, ExpiryReminderDays: pd.ExpiryReminderDays,
		ChildBarred: consent.ChildBarredByDefault(pd.Category)}
	set(&p.ChildBarred, pd.ChildBarred)
	if pd.Validity != nil {
		v, err := consent.ParseValidity(*pd.Validity)
		if err != nil {
			return consent.Purpose{}, err
		}
		p.Validity = v
	}
	return p, nil
}
