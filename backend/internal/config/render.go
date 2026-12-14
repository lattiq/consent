package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/notice"
)

// Content is the shipped content tree `consent config publish` renders with: the labels for
// {{mandatory}} and {{validity}} and the message templates per language. Notice templates are
// the fiduciary's own files, named in the config. [design section 10]
type Content struct {
	Labels   map[consent.Language]notice.Labels
	Messages map[consent.Language]map[string]string // lang -> template -> text
}

// LoadContent reads <dir>/labels.yaml and <dir>/messages/<lang>/<template>.txt for every
// language directory present. A language with some templates missing is an error.
func LoadContent(dir string) (*Content, error) {
	labels, err := notice.LoadLabels(filepath.Join(dir, "labels.yaml"))
	if err != nil {
		return nil, err
	}
	c := &Content{Labels: labels, Messages: map[consent.Language]map[string]string{}}
	entries, err := os.ReadDir(filepath.Join(dir, "messages"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		lang := consent.Language(e.Name())
		if !e.IsDir() || !consent.ValidLanguage(lang) {
			continue
		}
		c.Messages[lang] = map[string]string{}
		for _, t := range consent.Templates {
			text, err := os.ReadFile(filepath.Join(dir, "messages", e.Name(), t+".txt"))
			if err != nil {
				return nil, err
			}
			c.Messages[lang][t] = string(text)
		}
	}
	if _, ok := c.Messages[consent.English]; !ok {
		return nil, fmt.Errorf("%s: English message templates are required", dir)
	}
	return c, nil
}

// Render builds the bundle: every notice in every language and every message per language,
// template and purpose, reading notice files relative to dir and messages from content. It
// returns findings for an unresolved placeholder or a failed notice check rather than a bundle.
// The message link per purpose is the withdraw link of the latest notice covering it, else
// fiduciary.rights_link. [design sections 10 and 14]
func Render(f *File, dir string, content *Content) (*Bundle, []Finding, error) {
	if f.decodeErr != nil {
		return nil, Validate(f, nil), nil
	}
	r := &renderer{f: f, content: content, purposes: f.PurposesByID(), items: f.DataItemLabels()}
	b := &Bundle{File: *f, Notices: map[consent.ID]map[int]map[consent.Language]consent.Rendered{}}
	_ = b.File.Policy.CompilePrincipalPattern() // the caller has validated the pattern
	for i := range f.Notices {
		n := &f.Notices[i]
		texts := map[consent.Language]consent.Rendered{}
		for _, lang := range sortedLanguages(n.Text) {
			rendered, err := r.notice(i, n, lang, dir)
			if err != nil {
				return nil, nil, err
			}
			if rendered != nil {
				texts[lang] = *rendered
			}
		}
		if b.Notices[n.ID] == nil {
			b.Notices[n.ID] = map[int]map[consent.Language]consent.Rendered{}
		}
		b.Notices[n.ID][n.Version] = texts
	}
	if f.Messages != nil {
		b.Messages = r.messages()
	}
	if len(r.findings) > 0 {
		return nil, r.findings, nil
	}
	return b, nil, nil
}

type renderer struct {
	f        *File
	content  *Content
	purposes map[consent.ID]consent.Purpose
	items    map[consent.ID]consent.Text
	findings []Finding
}

func (r *renderer) add(path, format string, args ...any) {
	r.findings = append(r.findings, Finding{Path: path, Message: fmt.Sprintf(format, args...)})
}

// notice renders one notice in one language; nil with findings when it cannot be published.
func (r *renderer) notice(i int, n *NoticeFile, lang consent.Language, dir string) (*consent.Rendered, error) {
	path := fmt.Sprintf("/notices/%d/text/%s", i, lang)
	if !filepath.IsLocal(n.Text[lang]) {
		r.add(path, "%q must be a path inside the config directory", n.Text[lang])
		return nil, nil
	}
	template, err := os.ReadFile(filepath.Join(dir, n.Text[lang]))
	if err != nil {
		if os.IsNotExist(err) {
			r.add(path, "%v", err)
			return nil, nil
		}
		return nil, err
	}
	labels, ok := r.content.Labels[lang]
	if !ok {
		r.add(path, "no labels for %s in labels.yaml", lang)
		return nil, nil
	}
	if !r.placeholders(path, string(template), notice.DisplayTime) {
		return nil, nil
	}
	vars := notice.NoticeVars(r.f.Fiduciary, noticeOf(n, r.purposes), n.VerificationMethods[lang], r.purposes, r.items, lang, labels)
	text, err := notice.Render(string(template), vars)
	if err != nil {
		r.add(path, "%v", err)
		return nil, nil
	}
	out := &consent.Rendered{Text: text, Hash: notice.HashText(text)}
	if policy, ok := n.PrivacyPolicy[lang]; ok {
		if !filepath.IsLocal(policy) {
			r.add(fmt.Sprintf("/notices/%d/privacy_policy/%s", i, lang), "%q must be a path inside the config directory", policy)
			return nil, nil
		}
		raw, err := os.ReadFile(filepath.Join(dir, policy))
		if err != nil {
			if os.IsNotExist(err) {
				r.add(fmt.Sprintf("/notices/%d/privacy_policy/%s", i, lang), "%v", err)
				return nil, nil
			}
			return nil, err
		}
		text, err := notice.Normalise(string(raw))
		if err != nil {
			r.add(fmt.Sprintf("/notices/%d/privacy_policy/%s", i, lang), "%v", err)
			return nil, nil
		}
		out.PrivacyPolicyHash = notice.HashText(text)
	}
	for _, msg := range NoticeChecks(text, n, r.f, lang, labels) {
		r.add(path, "%s", msg)
	}
	return out, nil
}

// placeholders reports whether every placeholder in template is publish-time or of the one
// other kind the template may keep (display-time for notices, event-time for messages).
func (r *renderer) placeholders(path, template string, keep notice.Kind) bool {
	names, err := notice.Placeholders(template)
	if err != nil {
		r.add(path, "%v", err)
		return false
	}
	ok := true
	for _, name := range names {
		if k := notice.Classify(name); k != notice.PublishTime && k != keep {
			r.add(path, "placeholder {{%s}} is not allowed here", name)
			ok = false
		}
	}
	return ok
}

// messages renders every template per language and consent purpose. [design section 14]
func (r *renderer) messages() map[consent.Language]map[string]map[consent.ID]string {
	out := map[consent.Language]map[string]map[consent.ID]string{}
	for _, lang := range sortedLanguages(r.content.Messages) {
		out[lang] = map[string]map[consent.ID]string{}
		for _, tpl := range consent.Templates {
			path := fmt.Sprintf("/messages/%s/%s", lang, tpl)
			template, ok := r.content.Messages[lang][tpl]
			if !ok {
				r.add(path, "template missing")
				continue
			}
			if !r.placeholders(path, template, notice.EventTime) {
				continue
			}
			out[lang][tpl] = map[consent.ID]string{}
			for _, p := range r.f.Purposes {
				if p.LegalBasis != consent.BasisConsent {
					continue
				}
				text, err := notice.Render(template, notice.MessageVars(r.f.Fiduciary.Name, p.Label.In(lang), r.f.MessageLink(p.ID)))
				if err != nil {
					r.add(path, "%s: %v", p.ID, err)
					continue
				}
				out[lang][tpl][p.ID] = strings.TrimSuffix(text, "\n")
			}
		}
	}
	return out
}

// noticeOf pins the file's purpose versions on a notice declaration.
func noticeOf(n *NoticeFile, purposes map[consent.ID]consent.Purpose) consent.Notice {
	out := consent.Notice{ID: n.ID, Version: n.Version, Purposes: map[consent.ID]int{}, PurposeOrder: n.Purposes, Links: n.Links}
	for _, id := range n.Purposes {
		if p, ok := purposes[id]; ok {
			out.Purposes[id] = p.Version
		}
	}
	return out
}

func sortedLanguages[V any](m map[consent.Language]V) []consent.Language {
	langs := make([]consent.Language, 0, len(m))
	for l := range m {
		langs = append(langs, l)
	}
	sort.Slice(langs, func(i, j int) bool { return langs[i] < langs[j] })
	return langs
}

// NoticeChecks runs the R.3 checks from defaults/dpdpa.yaml on one rendered notice and returns a
// message per failure, each naming the clause. [design section 10, R.3]
func NoticeChecks(text string, n *NoticeFile, f *File, lang consent.Language, labels notice.Labels) []string {
	var out []string
	items := f.DataItemLabels()
	fail := func(c NoticeCheck, format string, args ...any) {
		out = append(out, fmt.Sprintf("%s: %s", c.Clause, fmt.Sprintf(format, args...)))
	}
	mandatory, optional := 0, 0
	for _, c := range Defaults.NoticeChecks {
		switch c.Check {
		case "notice_is_whole_document":
			if names, err := notice.Placeholders(text); err != nil || len(names) > len(notice.DisplayPlaceholdersIn(text)) {
				fail(c, "published text still carries a placeholder")
			}
		case "every_data_item_label_present":
			for _, id := range n.Purposes {
				for _, item := range f.PurposesByID()[id].DataItems {
					if label := items[item].In(lang); !strings.Contains(text, label) {
						fail(c, "data item %q label not found in rendered text", label)
					}
				}
			}
		case "every_purpose_description_present":
			for _, id := range n.Purposes {
				if d := f.PurposesByID()[id].Description.In(lang); !strings.Contains(text, d) {
					fail(c, "purpose %s description not found in rendered text", id)
				}
			}
		case "fiduciary_contact_present":
			if !strings.Contains(text, f.Fiduciary.ContactName) || !strings.Contains(text, f.Fiduciary.ContactEmail) {
				fail(c, "fiduciary contact not found in rendered text")
			}
		case "link_present":
			if link := linkNamed(n.Links, c.Link); link == "" || !strings.Contains(text, link) {
				fail(c, "%s link not found in rendered text", c.Link)
			}
		case "mandatory_and_optional_distinguishable":
			for _, id := range n.Purposes {
				if f.PurposesByID()[id].Mandatory {
					mandatory++
				} else {
					optional++
				}
			}
			if strings.Count(text, labels.Mandatory) < mandatory || strings.Count(text, labels.Optional) < optional {
				fail(c, "mandatory label missing for some purpose")
			}
		}
	}
	return out
}

func linkNamed(l consent.NoticeLinks, name string) string {
	switch name {
	case "withdraw":
		return l.Withdraw
	case "rights":
		return l.Rights
	case "complain_to_board":
		return l.ComplainToBoard
	}
	return ""
}

// ValidateBundle is what the server runs on a posted bundle: Validate on the file, then every
// rendered text is checked to be normalised, to hash to its claimed hash, to carry only
// display-time placeholders and to pass the notice checks; a notice whose text changed in any
// language since prev must carry a higher version. [ADR-0006, design section 9]
func ValidateBundle(b *Bundle, prev *Version, labels map[consent.Language]notice.Labels) []Finding {
	v := &validator{findings: Validate(&b.File, prev)}
	if b.File.decodeErr != nil {
		return v.findings
	}
	for i := range b.File.Notices {
		v.renderedNotice(b, prev, i, labels)
	}
	if b.File.Messages != nil {
		v.renderedMessages(b)
	}
	return v.findings
}

// renderedNotice checks every language of notice i and that republished text carries a new version.
func (v *validator) renderedNotice(b *Bundle, prev *Version, i int, labels map[consent.Language]notice.Labels) {
	n := &b.File.Notices[i]
	for _, lang := range sortedLanguages(n.Text) {
		path := fmt.Sprintf("/notices/%d/text/%s", i, lang)
		r, ok := b.Notices[n.ID][n.Version][lang]
		if !ok {
			v.add(path, "rendered text missing from bundle")
			continue
		}
		v.renderedText(path, r, n, &b.File, lang, labels[lang])
	}
	if textChanged(b, prev, n) {
		v.add(fmt.Sprintf("/notices/%d/version", i), "rendered text changed since version %d; version must increase", n.Version)
	}
}

// renderedText checks one rendered text is normalised, hashes to its claim and passes the notice checks.
func (v *validator) renderedText(path string, r consent.Rendered, n *NoticeFile, f *File, lang consent.Language, labels notice.Labels) {
	if !notice.IsNormalised(r.Text) || r.Hash != notice.HashText(r.Text) {
		v.add(path, "rendered text is not normalised or does not hash to %s", r.Hash)
	}
	if (n.PrivacyPolicy[lang] != "") != (r.PrivacyPolicyHash != "") {
		v.add(path, "privacy_policy_hash must be present exactly when the notice links a policy in this language")
	}
	for _, msg := range NoticeChecks(r.Text, n, f, lang, labels) {
		v.add(path, "%s", msg)
	}
}

// textChanged reports whether prev published this notice version with other rendered text.
func textChanged(b *Bundle, prev *Version, n *NoticeFile) bool {
	if prev == nil {
		return false
	}
	if old, ok := prev.Bundle.File.Notice(n.ID); !ok || old.Version != n.Version {
		return false
	}
	was, now := prev.Bundle.Notices[n.ID][n.Version], b.Notices[n.ID][n.Version]
	if len(was) != len(n.Text) {
		return true
	}
	for lang := range n.Text {
		r, ok := now[lang]
		if !ok {
			continue
		}
		if pr, ok := was[lang]; !ok || pr.Hash != r.Hash || pr.PrivacyPolicyHash != r.PrivacyPolicyHash {
			return true
		}
	}
	return false
}

// renderedMessages checks every consent purpose has an English message per template with no
// display-time placeholder left in it.
func (v *validator) renderedMessages(b *Bundle) {
	for _, tpl := range consent.Templates {
		for _, p := range b.File.Purposes {
			if p.LegalBasis != consent.BasisConsent {
				continue
			}
			text, ok := b.Messages[consent.English][tpl][p.ID]
			path := fmt.Sprintf("/messages/en/%s/%s", tpl, p.ID)
			if !ok {
				v.add(path, "rendered message missing from bundle")
				continue
			}
			for _, name := range placeholderNames(text) {
				if notice.Classify(name) != notice.EventTime {
					v.add(path, "placeholder {{%s}} left in a message", name)
				}
			}
		}
	}
}

func placeholderNames(text string) []string {
	names, _ := notice.Placeholders(text)
	return names
}
