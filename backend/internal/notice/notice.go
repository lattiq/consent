// Package notice renders the template subset used by content/: {{name}}
// variables and one repeated {{#purposes}} ... {{/purposes}} section. It
// normalises and hashes the result. Normalisation and hashing are specified in
// docs/design.md section 10 and must never change: every stored notice hash
// depends on them.
package notice

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/lattiq/consent/backend/internal/consent"
)

var (
	// ErrUnresolved is returned when a template references an unknown placeholder.
	ErrUnresolved = errors.New("notice: unresolved placeholder")
	// ErrSyntax is returned for stray braces or a tag outside the supported subset.
	ErrSyntax = errors.New("notice: template syntax")
)

// Vars are the publish-time values for one render: top-level variables and
// one map per purpose for the {{#purposes}} section.
type Vars struct {
	Top      map[string]string   // fiduciary_name, contact_name, contact_email, notice_version, withdraw_link, rights_link, board_link, verification_method; messages: fiduciary_name, purpose_name, link
	Purposes []map[string]string // purpose_name, purpose_description, data_items, mandatory, validity
}

// DisplayPlaceholders are left verbatim in the published text and filled by the
// screen. original_consent_date is reconstructible from import.original_at on the
// chain; child_name never enters the system. [design section 10]
var DisplayPlaceholders = []string{"child_name", "original_consent_date"}

// EventPlaceholders are left verbatim in a published message and filled by the
// engine when it writes the message event.
var EventPlaceholders = []string{"expiry_date"}

// Kind classifies a placeholder by who resolves it. [design section 10]
type Kind int

const (
	Unknown     Kind = iota
	PublishTime      // resolved by consent config publish; the result is hashed
	DisplayTime      // left in the hashed text; the screen fills it
	EventTime        // left in the hashed message; the engine fills it per event
)

var publishTime = map[string]bool{
	"fiduciary_name": true, "contact_name": true, "contact_email": true, "notice_version": true,
	"withdraw_link": true, "rights_link": true, "board_link": true, "verification_method": true,
	"purpose_name": true, "purpose_description": true, "data_items": true, "mandatory": true, "validity": true,
	"link": true,
}

// Classify reports the kind of a placeholder name.
func Classify(name string) Kind {
	switch {
	case publishTime[name]:
		return PublishTime
	case slices.Contains(DisplayPlaceholders, name):
		return DisplayTime
	case slices.Contains(EventPlaceholders, name):
		return EventTime
	}
	return Unknown
}

// Section is the one repeated block a template may contain.
const Section = "purposes"

var (
	tagRe  = regexp.MustCompile(`\{\{([#/]?)([a-z_]+)\}\}`)
	openRe = regexp.MustCompile(`(?m)^[ \t]*\{\{#` + Section + `\}\}[ \t]*\n?`)
	endRe  = regexp.MustCompile(`(?m)^[ \t]*\{\{/` + Section + `\}\}[ \t]*\n?`)
)

// Placeholders lists the distinct variable names a template references, in order of first use,
// after checking the template is within the subset: no stray braces, no tag but {{name}} and
// one {{#purposes}}...{{/purposes}} block.
func Placeholders(template string) ([]string, error) {
	if err := checkSyntax(template); err != nil {
		return nil, err
	}
	var names []string
	seen := map[string]bool{}
	for _, m := range tagRe.FindAllStringSubmatch(template, -1) {
		if m[1] != "" || seen[m[2]] {
			continue
		}
		seen[m[2]] = true
		names = append(names, m[2])
	}
	return names, nil
}

func checkSyntax(template string) error {
	if rest := tagRe.ReplaceAllString(template, ""); strings.ContainsAny(rest, "{}") {
		return fmt.Errorf("%w: stray brace", ErrSyntax)
	}
	opens, closes := 0, 0
	for _, m := range tagRe.FindAllStringSubmatch(template, -1) {
		switch {
		case m[1] == "":
		case m[2] != Section:
			return fmt.Errorf("%w: unsupported section {{%s%s}}", ErrSyntax, m[1], m[2])
		case m[1] == "#":
			opens++
		default:
			closes++
		}
	}
	if opens > 1 || opens != closes {
		return fmt.Errorf("%w: {{#%s}} must open once and close once", ErrSyntax, Section)
	}
	if opens == 1 && strings.Index(template, "{{#"+Section+"}}") > strings.Index(template, "{{/"+Section+"}}") {
		return fmt.Errorf("%w: {{/%s}} before {{#%s}}", ErrSyntax, Section, Section)
	}
	return nil
}

// Render substitutes publish-time placeholders, expands the purposes section,
// leaves display-time and event-time placeholders in place, and normalises.
// Any other unresolved placeholder is ErrUnresolved. A section tag alone on its
// line is removed with the line, as in Mustache.
func Render(template string, vars Vars) (string, error) {
	if err := checkSyntax(template); err != nil {
		return "", err
	}
	open := openRe.FindStringIndex(template)
	if open == nil {
		open = tagIndex(template, "{{#"+Section+"}}")
	}
	if open == nil {
		out, err := substitute(template, vars.Top, nil)
		if err != nil {
			return "", err
		}
		return Normalise(out)
	}
	end := endRe.FindStringIndex(template[open[1]:])
	if end == nil {
		end = tagIndex(template[open[1]:], "{{/"+Section+"}}")
	}
	body := template[open[1] : open[1]+end[0]]
	after := template[open[1]+end[1]:]

	var b strings.Builder
	head, err := substitute(template[:open[0]], vars.Top, nil)
	if err != nil {
		return "", err
	}
	b.WriteString(head)
	for _, p := range vars.Purposes {
		s, err := substitute(body, vars.Top, p)
		if err != nil {
			return "", err
		}
		b.WriteString(s)
	}
	tail, err := substitute(after, vars.Top, nil)
	if err != nil {
		return "", err
	}
	b.WriteString(tail)
	return Normalise(b.String())
}

func tagIndex(s, tag string) []int {
	i := strings.Index(s, tag)
	if i < 0 {
		return nil
	}
	return []int{i, i + len(tag)}
}

// substitute resolves {{name}} tags from scope (the purpose) then top, leaving display-time and
// event-time names verbatim.
func substitute(s string, top, scope map[string]string) (string, error) {
	var unresolved error
	out := tagRe.ReplaceAllStringFunc(s, func(tag string) string {
		name := tag[2 : len(tag)-2]
		if v, ok := scope[name]; ok {
			return v
		}
		if v, ok := top[name]; ok {
			return v
		}
		if k := Classify(name); k == DisplayTime || k == EventTime {
			return tag
		}
		if unresolved == nil {
			unresolved = fmt.Errorf("%w: {{%s}}", ErrUnresolved, name)
		}
		return tag
	})
	return out, unresolved
}

// Fill replaces the named placeholders in a published text, leaving every other tag as it is.
// The engine fills expiry_date in messages; the verifier fills original_consent_date in notices.
func Fill(text string, values map[string]string) string {
	for name, v := range values {
		text = strings.ReplaceAll(text, "{{"+name+"}}", v)
	}
	return text
}

// DisplayPlaceholdersIn lists the display-time placeholders a published text still carries,
// in the order of DisplayPlaceholders. [CAP-1, GET /v1/notices/{id}]
func DisplayPlaceholdersIn(text string) []string {
	var out []string
	for _, name := range DisplayPlaceholders {
		if strings.Contains(text, "{{"+name+"}}") {
			out = append(out, name)
		}
	}
	return out
}

// ErrInvalidUTF8 is returned by Normalise for text that is not valid UTF-8.
var ErrInvalidUTF8 = errors.New("notice: text is not valid UTF-8")

// Normalise applies the four steps: NFC, LF line endings, no trailing
// whitespace per line, exactly one trailing LF. Leading byte order marks are dropped first, all
// of them, so that normalising twice changes nothing. Text that is not valid UTF-8 is
// refused, because NFC would silently replace the bad bytes. [design section 10]
func Normalise(text string) (string, error) {
	if !utf8.ValidString(text) {
		return "", ErrInvalidUTF8
	}
	text = norm.NFC.String(strings.TrimLeft(text, "\uFEFF"))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// IsNormalised reports whether text is valid UTF-8 and a fixed point of Normalise.
func IsNormalised(text string) bool {
	n, err := Normalise(text)
	return err == nil && n == text
}

// HashText returns "sha256:<hex>" of the normalised text.
func HashText(normalised string) consent.Hash {
	sum := sha256.Sum256([]byte(normalised))
	return consent.Hash("sha256:" + hex.EncodeToString(sum[:]))
}

// Labels are the per-language words for mandatory and validity, from content/labels.yaml.
type Labels struct {
	Mandatory, Optional, UntilWithdrawn, Days, Months, Years string
}

// Validity renders a validity in words: "Until you withdraw", "365 days". [design section 10]
func (l Labels) Validity(v consent.Validity) string {
	switch {
	case v.Years != 0:
		return count(l.Years, v.Years)
	case v.Months != 0:
		return count(l.Months, v.Months)
	case v.Days != 0:
		return count(l.Days, v.Days)
	}
	return l.UntilWithdrawn
}

func count(label string, n int) string {
	return strings.ReplaceAll(label, "{{n}}", strconv.Itoa(n))
}

// NoticeVars builds the variable set for one notice in one language from the
// config in force, the notice's verification method text and the language's labels.
// verification_method is set only when given, so a template that uses it fails to
// render unless the notice declares it for the language. [CAP-4, design section 9]
func NoticeVars(f consent.Fiduciary, n consent.Notice, verificationMethod string, purposes map[consent.ID]consent.Purpose, items map[consent.ID]consent.Text, lang consent.Language, l Labels) Vars {
	top := map[string]string{
		"fiduciary_name": f.Name,
		"contact_name":   f.ContactName,
		"contact_email":  f.ContactEmail,
		"notice_version": strconv.Itoa(n.Version),
		"withdraw_link":  n.Links.Withdraw,
		"rights_link":    n.Links.Rights,
		"board_link":     n.Links.ComplainToBoard,
	}
	if verificationMethod != "" {
		top["verification_method"] = verificationMethod
	}
	var ps []map[string]string
	for _, id := range Order(n) {
		p, ok := purposes[id]
		if !ok {
			continue
		}
		labels := make([]string, 0, len(p.DataItems))
		for _, item := range p.DataItems {
			labels = append(labels, items[item].In(lang))
		}
		mandatory := l.Optional
		if p.Mandatory {
			mandatory = l.Mandatory
		}
		ps = append(ps, map[string]string{
			"purpose_name":        p.Label.In(lang),
			"purpose_description": p.Description.In(lang),
			"data_items":          strings.Join(labels, ", "),
			"mandatory":           mandatory,
			"validity":            l.Validity(p.Validity),
		})
	}
	return Vars{Top: top, Purposes: ps}
}

// MessageVars builds the variable set for one message template, purpose and language. [design section 14]
func MessageVars(fiduciaryName, purposeName, link string) Vars {
	return Vars{Top: map[string]string{"fiduciary_name": fiduciaryName, "purpose_name": purposeName, "link": link}}
}

// Order returns the purpose ids of n in notice order, falling back to id order when the
// notice carries none.
func Order(n consent.Notice) []consent.ID {
	if len(n.PurposeOrder) > 0 {
		return n.PurposeOrder
	}
	ids := make([]consent.ID, 0, len(n.Purposes))
	for id := range n.Purposes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
