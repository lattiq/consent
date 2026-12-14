package config

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/notice"
)

const (
	exampleDir = "../../examples/lending"
	contentDir = "../../content"
)

func example(t *testing.T) *File {
	t.Helper()
	f, err := Load(filepath.Join(exampleDir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func content(t *testing.T) *Content {
	t.Helper()
	c, err := LoadContent(contentDir)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func render(t *testing.T, f *File) *Bundle {
	t.Helper()
	b, findings, err := Render(f, exampleDir, content(t))
	if err != nil || len(findings) > 0 {
		t.Fatalf("render: %v %+v", err, findings)
	}
	return b
}

func published(t *testing.T, f *File, n int) Version {
	t.Helper()
	b := render(t, f)
	h, err := HashBundle(b)
	if err != nil {
		t.Fatal(err)
	}
	return Version{Number: n, Hash: h, PublishedAt: time.Date(2026, 1, n, 0, 0, 0, 0, time.UTC), PublishedBy: "admin", Bundle: *b}
}

func paths(findings []Finding) string {
	var ps []string
	for _, f := range findings {
		ps = append(ps, f.Path+": "+f.Message)
	}
	return strings.Join(ps, "\n")
}

func wantFinding(t *testing.T, findings []Finding, path, contains string) {
	t.Helper()
	for _, f := range findings {
		if f.Path == path && strings.Contains(f.Message, contains) {
			return
		}
	}
	t.Fatalf("no finding at %s containing %q; got:\n%s", path, contains, paths(findings))
}

func TestExampleValidatesAndRenders(t *testing.T) {
	f := example(t)
	if findings := Validate(f, nil); len(findings) > 0 {
		t.Fatalf("example must validate:\n%s", paths(findings))
	}
	if f.Policy != (consent.Policy{ExplicitAcceptMandatory: true, OldNoticeCapture: consent.AcceptAndFlag, MappedSystemsOnly: true, ReaskAfterDeclineDays: 90, SupersededGraceDays: 30, ExpiryReminderDays: 30}) {
		t.Fatalf("policy: %+v", f.Policy)
	}
	offers, _ := f.Purpose("loan-offers-sms")
	if !offers.ChildBarred || offers.Category != consent.TargetedAdvertising || offers.Validity != (consent.Validity{Days: 365}) || !offers.NeedsReconsent || *offers.ExpiryReminderDays != 30 {
		t.Fatalf("purpose: %+v", offers)
	}
	b := render(t, f)
	en, ok := b.Rendered("onboarding", 5, "en")
	hi, _ := b.Rendered("onboarding", 5, "hi")
	if !ok || en.Hash != notice.HashText(en.Text) || hi.Hash == en.Hash || strings.Contains(en.Text, "{{") {
		t.Fatalf("rendered: %+v", en)
	}
	if !strings.Contains(en.Text, "Loan underwriting") || !strings.Contains(hi.Text, "क्रेडिट ब्यूरो स्कोर") {
		t.Fatal("rendered text lacks purpose content")
	}
	if len(b.Messages) != len(consent.Languages) {
		t.Fatalf("messages rendered for %d languages", len(b.Messages))
	}
	given, _, ok := b.MessageText("hi", consent.TemplateConsentGiven, "loan-offers-sms")
	if !ok || !strings.Contains(given, "https://acme-lending.example/consent") || !strings.Contains(given, "SMS पर ऋण ऑफ़र") || strings.HasSuffix(given, "\n") {
		t.Fatalf("hindi message: %q", given)
	}
	if _, ok := b.Messages["en"][consent.TemplateConsentGiven]["account-servicing"]; ok {
		t.Fatal("legitimate-use purposes get no messages")
	}
	if renewed, _, _ := b.MessageText("en", consent.TemplateConsentRenewed, "loan-offers-sms"); !strings.Contains(renewed, "{{expiry_date}}") {
		t.Fatalf("expiry_date must remain: %q", renewed)
	}
	if fallback, lang, ok := b.MessageText("xx", consent.TemplateConsentGiven, "loan-offers-sms"); !ok || lang != consent.English || fallback != b.Messages["en"][consent.TemplateConsentGiven]["loan-offers-sms"] {
		t.Fatal("English fallback")
	}
	if findings := ValidateBundle(b, nil, content(t).Labels); len(findings) > 0 {
		t.Fatalf("bundle must validate:\n%s", paths(findings))
	}
	h1, _ := HashBundle(b)
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var back Bundle
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	h2, _ := HashBundle(&back)
	if h1 != h2 || !strings.HasPrefix(string(h1), "sha256:") {
		t.Fatalf("bundle hash does not survive a JSON round trip: %s %s", h1, h2)
	}
	if findings := ValidateBundle(&back, nil, content(t).Labels); len(findings) > 0 {
		t.Fatalf("round-tripped bundle must validate:\n%s", paths(findings))
	}
	var wire map[string]json.RawMessage
	_ = json.Unmarshal(data, &wire)
	for _, key := range []string{"config", "notices", "messages"} {
		if _, ok := wire[key]; !ok {
			t.Fatalf("bundle wire shape lacks %s", key)
		}
	}
	var cfg map[string]any
	_ = json.Unmarshal(wire["config"], &cfg)
	if cfg["policy"].(map[string]any)["defaults"] != DefaultsName || cfg["purposes"].([]any)[0].(map[string]any)["status"] != "live" {
		t.Fatalf("config wire shape: %v", cfg["policy"])
	}
}

func TestLoadJSONAndDecodeErrors(t *testing.T) {
	f := example(t)
	data, _ := json.Marshal(f)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(g)
	if string(again) != string(data) {
		t.Fatalf("JSON round trip differs:\n%s\n%s", data, again)
	}

	bad := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(bad, []byte("fiduciary: 1\npurposes: [{id: x, version: \"five\"}]\n"), 0o600)
	g, err = Load(bad)
	if err != nil {
		t.Fatalf("a document that parses must load: %v", err)
	}
	findings := Validate(g, nil)
	if len(findings) == 0 {
		t.Fatal("shape errors must surface as findings")
	}
	wantFinding(t, findings, "/purposes/0/version", "")
	if b, fs, err := Render(g, dir, content(t)); b != nil || len(fs) == 0 || err != nil {
		t.Fatal("Render of an undecodable file must return the findings")
	}

	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("missing file")
	}
	_ = os.WriteFile(filepath.Join(dir, "garbage.yaml"), []byte(":\n  - :\n :"), 0o600)
	if _, err := Load(filepath.Join(dir, "garbage.yaml")); err == nil {
		t.Fatal("unparseable file")
	}
}

func TestSchemaFindings(t *testing.T) {
	f := example(t)
	f.Purposes[1].Clause = ""
	f.Notices[0].Text = map[consent.Language]string{"hi": "x.md"}
	f.Fiduciary.ContactEmail = "not-an-email"
	findings := Validate(f, nil)
	wantFinding(t, findings, "/purposes/1", "clause")
	wantFinding(t, findings, "/notices/0/text", "en")
	wantFinding(t, findings, "/fiduciary/contact/email", "")
}

func TestReferenceFindings(t *testing.T) {
	f := example(t)
	f.DataItems = append(f.DataItems, DataItem{ID: "pan", Label: consent.Text{"en": "x"}})
	f.Systems = append(f.Systems, System{ID: "los", Label: "x"})
	f.Purposes[0].DataItems = append(f.Purposes[0].DataItems, "ghost")
	f.Purposes[0].Systems = append(f.Purposes[0].Systems, "nobody")
	f.Purposes[3].Retired = true
	f.Messages.System = "unknown"
	f.Notices = append(f.Notices, NoticeFile{ID: "onboarding", Version: 1, Purposes: []consent.ID{"nope"}, Text: map[consent.Language]string{"en": "x"}})
	f.Channels = []consent.ID{"app", "kiosk", "kiosk"}
	findings := Validate(f, nil)
	wantFinding(t, findings, "/data_items/4/id", "duplicate")
	wantFinding(t, findings, "/systems/5/id", "duplicate")
	wantFinding(t, findings, "/purposes/0/data_items/3", "unknown data item ghost")
	wantFinding(t, findings, "/purposes/0/systems/2", "unknown system nobody")
	wantFinding(t, findings, "/notices/0/purposes/3", "retired")
	wantFinding(t, findings, "/notices/1/purposes/0", "unknown purpose")
	wantFinding(t, findings, "/notices/1/id", "duplicate")
	wantFinding(t, findings, "/messages/system", "unknown system")
	wantFinding(t, findings, "/channels/0", "default")
	wantFinding(t, findings, "/channels/2", "duplicate")
}

func TestPrincipalIDPatternFindings(t *testing.T) {
	f := example(t)
	f.Policy.PrincipalIDPattern = `[a-f0-9]{64}`
	if findings := Validate(f, nil); len(findings) > 0 {
		t.Fatalf("valid pattern: %+v", findings)
	}
	f.Policy.PrincipalIDPattern = `(unclosed`
	wantFinding(t, Validate(f, nil), "/policy/principal_id_pattern", "RE2")
}

func TestLanguageAndLinkFindings(t *testing.T) {
	f := example(t)
	delete(f.Purposes[2].Label, "hi")
	delete(f.DataItems[0].Label, "hi")
	f.Notices[0].VerificationMethods = consent.Text{"en": "DigiLocker"}
	f.Notices[0].PrivacyPolicy = map[consent.Language]string{"ta": "policy.md"}
	findings := Validate(f, nil)
	wantFinding(t, findings, "/notices/0/text/hi", "purpose loan-offers-sms has no label in hi")
	wantFinding(t, findings, "/notices/0/text/hi", "data item mobile has no label in hi")
	wantFinding(t, findings, "/notices/0/verification_methods", "missing in hi")
	wantFinding(t, findings, "/notices/0/privacy_policy/ta", "")

	g := example(t)
	g.Notices[0].Purposes = []consent.ID{"loan-underwriting"}
	g.Fiduciary.RightsLink = ""
	wantFinding(t, Validate(g, nil), "/fiduciary/rights_link", "partner-cross-sell")
	if g.MessageLink("loan-underwriting") != "https://acme-lending.example/consent" || g.MessageLink("partner-cross-sell") != "" {
		t.Fatal("MessageLink")
	}
}

func TestPurposeVersionRules(t *testing.T) {
	prev := published(t, example(t), 1)
	cases := []struct {
		name   string
		mutate func(f *File)
		path   string
		msg    string
	}{
		{"data items changed, version kept", func(f *File) { f.Purposes[0].DataItems = []consent.ID{"pan"} }, "/purposes/0/version", "data_items changed since version 1; version must increase and needs_reconsent must be true"},
		{"data items changed, bumped, no reconsent", func(f *File) { f.Purposes[0].DataItems = []consent.ID{"pan"}; f.Purposes[0].Version = 2 }, "/purposes/0/needs_reconsent", "must be true"},
		{"legal basis changed, version kept", func(f *File) { f.Purposes[0].LegalBasis = consent.BasisLegitimateUse; f.Purposes[0].Clause = "7(a)" }, "/purposes/0/version", "legal_basis, clause changed"},
		{"validity changed, version kept", func(f *File) { f.Purposes[2].Validity = consent.Validity{Years: 2} }, "/purposes/2/version", "validity changed since version 3; version must increase"},
		{"mandatory changed, version kept", func(f *File) { f.Purposes[3].Mandatory = true }, "/purposes/3/version", "mandatory changed"},
		{"child_barred changed, version kept", func(f *File) { f.Purposes[3].ChildBarred = false }, "/purposes/3/version", "child_barred changed"},
		{"continues changed, version kept", func(f *File) { f.Purposes[0].ContinuesAfterWithdrawal = nil }, "/purposes/0/version", "continues_after_withdrawal changed"},
		{"unchanged but bumped", func(f *File) { f.Purposes[1].Version = 2 }, "/purposes/1/version", "version must stay 1"},
		{"unchanged but needs_reconsent flipped", func(f *File) { f.Purposes[0].NeedsReconsent = true }, "/purposes/0/needs_reconsent", "must stay false"},
		{"removed", func(f *File) { f.Purposes = f.Purposes[1:]; f.Notices[0].Purposes = f.Notices[0].Purposes[1:] }, "/purposes", "loan-underwriting was published at version 1 and cannot be removed"},
		{"notice purposes changed, version kept", func(f *File) { f.Notices[0].Purposes = f.Notices[0].Purposes[:3] }, "/notices/0/version", "purposes changed"},
		{"notice links changed, version kept", func(f *File) { f.Notices[0].Links.Rights = "https://other" }, "/notices/0/version", "links changed"},
		{"notice verification changed, version kept", func(f *File) { f.Notices[0].VerificationMethods = consent.Text{"en": "x", "hi": "y"} }, "/notices/0/version", "verification_methods changed"},
		{"pinned purpose version changed, notice version kept", func(f *File) { f.Purposes[3].Mandatory = true; f.Purposes[3].Version = 2 }, "/notices/0/version", "purpose versions changed"},
		{"notice unchanged but bumped", func(f *File) { f.Notices[0].Version = 6 }, "/notices/0/version", "version must stay 5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := example(t)
			c.mutate(f)
			wantFinding(t, Validate(f, &prev), c.path, c.msg)
		})
	}

	t.Run("allowed changes", func(t *testing.T) {
		f := example(t)
		f.Purposes[3].Mandatory = true
		f.Purposes[3].Version = 2
		f.Purposes[3].Label["en"] = "Partner offers (renamed)"
		f.Notices[0].Version = 6
		f.Purposes = append(f.Purposes, consent.Purpose{ID: "new", Version: 1, Label: consent.Text{"en": "New"}, Description: consent.Text{"en": "New."}, DataItems: []consent.ID{"mobile"}, LegalBasis: consent.BasisConsent, Systems: []consent.ID{"los"}})
		if findings := Validate(f, &prev); len(findings) > 0 {
			t.Fatalf("unexpected findings:\n%s", paths(findings))
		}
	})
	t.Run("retired purposes", func(t *testing.T) {
		f := example(t)
		f.Purposes[3].Retired = true
		f.Notices[0].Purposes = f.Notices[0].Purposes[:3]
		f.Notices[0].Version = 6
		if findings := Validate(f, &prev); len(findings) > 0 {
			t.Fatalf("retiring:\n%s", paths(findings))
		}
		retired := published(t, f, 2)
		g := example(t)
		g.Notices[0].Purposes = g.Notices[0].Purposes[:3]
		g.Notices[0].Version = 6
		wantFinding(t, Validate(g, &retired), "/purposes/3/status", "cannot be un-retired")
		g.Purposes[3].Retired = true
		g.Purposes[3].Mandatory = true
		g.Purposes[3].Version = 2
		wantFinding(t, Validate(g, &retired), "/purposes/3/version", "retired and keeps version 1")
	})
}

func TestBundleTextChangeRule(t *testing.T) {
	prev := published(t, example(t), 1)
	labels := content(t).Labels
	b := render(t, example(t))
	if findings := ValidateBundle(b, &prev, labels); len(findings) > 0 {
		t.Fatalf("same text, same version:\n%s", paths(findings))
	}
	changed := render(t, example(t))
	en := changed.Notices["onboarding"][5]["en"]
	en.Text = strings.Replace(en.Text, "asks your permission", "requests your permission", 1)
	en.Hash = notice.HashText(en.Text)
	changed.Notices["onboarding"][5]["en"] = en
	wantFinding(t, ValidateBundle(changed, &prev, labels), "/notices/0/version", "rendered text changed since version 5")

	tampered := render(t, example(t))
	hi := tampered.Notices["onboarding"][5]["hi"]
	hi.Text += "extra"
	tampered.Notices["onboarding"][5]["hi"] = hi
	wantFinding(t, ValidateBundle(tampered, nil, labels), "/notices/0/text/hi", "not normalised or does not hash")

	missing := render(t, example(t))
	delete(missing.Notices["onboarding"][5], "hi")
	wantFinding(t, ValidateBundle(missing, nil, labels), "/notices/0/text/hi", "missing")
	delete(missing.Messages["en"][consent.TemplateConsentGiven], "loan-offers-sms")
	wantFinding(t, ValidateBundle(missing, nil, labels), "/messages/en/consent_given/loan-offers-sms", "missing")

	stripped := render(t, example(t))
	en = stripped.Notices["onboarding"][5]["en"]
	en.Text, _ = notice.Normalise(strings.Replace(en.Text, "dpo@acme-lending.example", "", 1))
	en.Hash = notice.HashText(en.Text)
	stripped.Notices["onboarding"][5]["en"] = en
	wantFinding(t, ValidateBundle(stripped, nil, labels), "/notices/0/text/en", "Act s.6(3): fiduciary contact not found")
}

func TestRenderFindings(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	standard, _ := os.ReadFile(filepath.Join(contentDir, "notices/en/standard.md"))
	child, _ := os.ReadFile(filepath.Join(contentDir, "notices/en/child.md"))
	write("ok.md", string(standard))
	write("unknown.md", strings.Replace(string(standard), "{{fiduciary_name}}", "{{company}}", 1))
	write("child.md", string(child))
	write("nodesc.md", strings.Replace(string(standard), "{{purpose_description}}", "", 1))
	write("nolink.md", strings.Replace(string(standard), "{{withdraw_link}}", "", 1))
	write("event.md", string(standard)+"\n{{expiry_date}}\n")
	write("nomandatory.md", strings.Replace(string(standard), "{{mandatory}}", "", 1))
	c := content(t)

	cases := []struct {
		name string
		path string
		msg  string
		text string
	}{
		{"unknown placeholder", "/notices/0/text/en", "placeholder {{company}} is not allowed", "unknown.md"},
		{"verification method undeclared", "/notices/0/text/en", "unresolved placeholder: {{verification_method}}", "child.md"},
		{"description missing", "/notices/0/text/en", "R.3(b)(ii)", "nodesc.md"},
		{"withdraw link missing", "/notices/0/text/en", "R.3(c)(i)", "nolink.md"},
		{"event placeholder in a notice", "/notices/0/text/en", "{{expiry_date}} is not allowed", "event.md"},
		{"mandatory label missing", "/notices/0/text/en", "mandatory label missing", "nomandatory.md"},
		{"file missing", "/notices/0/text/en", "no such file", "absent.md"},
		{"text path leaves the directory", "/notices/0/text/en", "inside the config directory", "../ok.md"},
		{"absolute text path", "/notices/0/text/en", "inside the config directory", "/etc/passwd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := example(t)
			f.Notices[0].Text = map[consent.Language]string{"en": tc.text}
			b, findings, err := Render(f, dir, c)
			if err != nil || b != nil {
				t.Fatalf("expected findings, got bundle %v err %v", b != nil, err)
			}
			wantFinding(t, findings, tc.path, tc.msg)
		})
	}
	t.Run("privacy policy path leaves the directory", func(t *testing.T) {
		f := example(t)
		f.Notices[0].Text = map[consent.Language]string{"en": "ok.md"}
		f.Notices[0].PrivacyPolicy = map[consent.Language]string{"en": "../policy.md"}
		b, findings, err := Render(f, dir, c)
		if err != nil || b != nil {
			t.Fatalf("expected findings, got bundle %v err %v", b != nil, err)
		}
		wantFinding(t, findings, "/notices/0/privacy_policy/en", "inside the config directory")
	})
	t.Run("child notice with verification method and privacy policy", func(t *testing.T) {
		write("policy.md", "Our policy.\r\n\r\n")
		f := example(t)
		f.Notices[0].Text = map[consent.Language]string{"en": "child.md"}
		f.Notices[0].VerificationMethods = consent.Text{"en": "DigiLocker"}
		f.Notices[0].PrivacyPolicy = map[consent.Language]string{"en": "policy.md"}
		b, findings, err := Render(f, dir, c)
		if err != nil || len(findings) > 0 {
			t.Fatalf("%v %s", err, paths(findings))
		}
		r := b.Notices["onboarding"][5]["en"]
		if !strings.Contains(r.Text, "{{child_name}}") || r.PrivacyPolicyHash != notice.HashText("Our policy.\n") {
			t.Fatalf("%+v", r)
		}
		if findings := ValidateBundle(b, nil, c.Labels); len(findings) > 0 {
			t.Fatalf("bundle:\n%s", paths(findings))
		}
	})
	t.Run("display placeholder in a message", func(t *testing.T) {
		bad := &Content{Labels: c.Labels, Messages: map[consent.Language]map[string]string{"en": {}}}
		for k, v := range c.Messages["en"] {
			bad.Messages["en"][k] = v
		}
		bad.Messages["en"][consent.TemplateConsentGiven] = "Dear {{child_name}}, {{link}}"
		delete(bad.Messages["en"], consent.TemplateExpiryReminder)
		f := example(t)
		f.Notices[0].Text = map[consent.Language]string{"en": "ok.md"}
		_, findings, _ := Render(f, dir, bad)
		wantFinding(t, findings, "/messages/en/consent_given", "{{child_name}} is not allowed")
		wantFinding(t, findings, "/messages/en/expiry_reminder", "template missing")
	})
	t.Run("no message system renders no messages", func(t *testing.T) {
		f := example(t)
		f.Messages = nil
		f.Notices[0].Text = map[consent.Language]string{"en": "ok.md"}
		b, findings, err := Render(f, dir, c)
		if err != nil || len(findings) > 0 || len(b.Messages) != 0 {
			t.Fatalf("%v %s %d", err, paths(findings), len(b.Messages))
		}
		if findings := ValidateBundle(b, nil, c.Labels); len(findings) > 0 {
			t.Fatalf("bundle:\n%s", paths(findings))
		}
	})
}

func TestDefaults(t *testing.T) {
	if Defaults.Policy != (consent.Policy{ExplicitAcceptMandatory: true, OldNoticeCapture: consent.AcceptAndFlag, MappedSystemsOnly: true, ReaskAfterDeclineDays: 90, SupersededGraceDays: 30, ExpiryReminderDays: 30}) {
		t.Fatalf("policy defaults: %+v", Defaults.Policy)
	}
	if len(Defaults.Channels) != 8 || Defaults.Channels[0] != "app" || len(Defaults.NoticeChecks) != 8 {
		t.Fatalf("defaults: %+v", Defaults)
	}
	f := &File{Channels: []consent.ID{"kiosk"}}
	if set := f.ChannelSet(); !set["kiosk"] || !set["ivr"] || len(set) != 9 {
		t.Fatalf("ChannelSet: %v", set)
	}
	if _, err := ParseDefaults([]byte("policy: {}\n")); err == nil {
		t.Fatal("incomplete defaults accepted")
	}
}

type fakeSource struct {
	versions []Version
	err      error
	ch       chan struct{}
}

func (s *fakeSource) Versions(context.Context) ([]Version, error) { return s.versions, s.err }
func (s *fakeSource) Watch(context.Context) (<-chan struct{}, error) {
	return s.ch, nil
}

func TestHistoryRecordsReloadOutcome(t *testing.T) {
	v1 := published(t, example(t), 1)
	src := &fakeSource{versions: []Version{v1}, ch: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, err := NewHistory(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if at, err := h.LastReload(); at.IsZero() || err != nil {
		t.Fatalf("after load: %v %v", at, err)
	}
	src.err = errors.New("database unreachable")
	if err := h.Reload(ctx, src); err == nil {
		t.Fatal("Reload swallowed the error")
	}
	if _, err := h.LastReload(); err == nil || h.Current().Number != 1 {
		t.Fatalf("failed reload: %v, current %v", err, h.Current())
	}
	src.err = nil
	if err := h.Reload(ctx, src); err != nil {
		t.Fatal(err)
	}
	if _, err := h.LastReload(); err != nil {
		t.Fatalf("recovered reload still reports %v", err)
	}
}

func TestHistory(t *testing.T) {
	v1 := published(t, example(t), 1)
	f2 := example(t)
	f2.Purposes[3].Validity = consent.Validity{Days: 90}
	f2.Purposes[3].Version = 2
	f2.Notices[0].Version = 6
	v2 := published(t, f2, 2)
	f3 := example(t)
	f3.Purposes[3].Validity = consent.Validity{Days: 90}
	f3.Purposes[3].Version = 2
	f3.Purposes[2].DataItems = []consent.ID{"mobile"}
	f3.Purposes[2].Version = 4
	f3.Purposes[2].NeedsReconsent = true
	f3.Notices[0].Version = 7
	v3 := published(t, f3, 3)

	src := &fakeSource{versions: []Version{v3, v1}, ch: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, err := NewHistory(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if h.Current().Number != 3 || len(h.Versions()) != 2 {
		t.Fatal("sorted and current")
	}
	src.versions = []Version{v1, v2, v3}
	src.ch <- struct{}{}
	deadline := time.Now().Add(2 * time.Second)
	for len(h.Versions()) != 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := h.Get(2); !ok {
		t.Fatal("reload on watch")
	}

	if at, ok := h.SupersededAt("loan-offers-sms", 3); !ok || !at.Equal(v3.PublishedAt) {
		t.Fatalf("SupersededAt offers v3 = %v %v", at, ok)
	}
	if _, ok := h.SupersededAt("loan-offers-sms", 4); ok {
		t.Fatal("current version is not superseded")
	}
	if _, ok := h.SupersededAt("partner-cross-sell", 1); ok {
		t.Fatal("a bump without needs_reconsent does not supersede")
	}
	if h.SupersededBelow("loan-offers-sms") != 4 || h.SupersededBelow("partner-cross-sell") != 0 {
		t.Fatal("SupersededBelow")
	}
	if p, ok := h.PurposeAt("partner-cross-sell", 1); !ok || p.Validity != (consent.Validity{Days: 180}) {
		t.Fatal("PurposeAt old version")
	}
	if p, ok := h.PurposeAt("partner-cross-sell", 2); !ok || p.Validity != (consent.Validity{Days: 90}) {
		t.Fatal("PurposeAt new version")
	}
	if _, ok := h.PurposeAt("partner-cross-sell", 9); ok {
		t.Fatal("PurposeAt unknown version")
	}
	old, ok := h.Notice("onboarding", 5)
	if !ok || old.Purposes["partner-cross-sell"] != 1 || old.Purposes["loan-offers-sms"] != 3 || len(old.Texts) != 2 || old.PurposeOrder[0] != "loan-underwriting" {
		t.Fatalf("old notice: %+v", old)
	}
	cur, ok := h.Notice("onboarding", 0)
	if !ok || cur.Version != 7 || cur.Purposes["loan-offers-sms"] != 4 || cur.Texts["en"].Hash != v3.Bundle.Notices["onboarding"][7]["en"].Hash {
		t.Fatalf("current notice: %+v", cur)
	}
	if !h.IsCurrentNotice("onboarding", 7) || h.IsCurrentNotice("onboarding", 5) || h.IsCurrentNotice("other", 1) {
		t.Fatal("IsCurrentNotice")
	}
	if _, ok := h.Notice("onboarding", 9); ok {
		t.Fatal("unknown notice version")
	}
	if !h.Mapped("sms-campaigns", "loan-offers-sms") || h.Mapped("sms-campaigns", "loan-underwriting") {
		t.Fatal("Mapped")
	}
	if got := h.MappedPurposes("los"); len(got) != 2 || got[0] != "loan-underwriting" {
		t.Fatalf("MappedPurposes = %v", got)
	}
	if by := h.SystemsByPurpose(); len(by["account-servicing"]) != 3 || by["partner-cross-sell"][0] != "partner-gateway" {
		t.Fatalf("SystemsByPurpose = %v", by)
	}
	h.Add(v3)
	h.Add(Version{Number: 4, PublishedAt: v3.PublishedAt.Add(time.Hour), Bundle: v3.Bundle})
	if len(h.Versions()) != 4 || h.Current().Number != 4 {
		t.Fatal("Add")
	}

	empty := NewHistoryFrom()
	if empty.Current() != nil || empty.MappedPurposes("x") != nil || empty.SystemsByPurpose() != nil {
		t.Fatal("empty history")
	}
	if _, ok := empty.Notice("onboarding", 0); ok {
		t.Fatal("empty history notice")
	}
	if _, ok := empty.Purpose("loan-offers-sms"); ok {
		t.Fatal("empty history purpose")
	}
}

func TestIntValueRejectsWrapAround(t *testing.T) {
	if n, ok := intValue(uint64(7)); !ok || n != 7 {
		t.Errorf("intValue(7) = %d, %v", n, ok)
	}
	if _, ok := intValue(uint64(math.MaxUint64)); ok {
		t.Error("a uint64 beyond int accepted")
	}
}
