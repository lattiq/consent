package notice

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lattiq/consent/backend/internal/consent"
)

const contentDir = "../../content"

var (
	fiduciary = consent.Fiduciary{Name: "Acme Lending Pvt Ltd", ContactName: "Data Protection Officer", ContactEmail: "dpo@acme.example"}
	purposes  = map[consent.ID]consent.Purpose{
		"offers": {ID: "offers", Label: consent.Text{"en": "Loan offers", "hi": "ऋण ऑफ़र"}, Description: consent.Text{"en": "Send offers by SMS."}, DataItems: []consent.ID{"mobile", "score"}, Validity: consent.Validity{Days: 365}},
		"kyc":    {ID: "kyc", Label: consent.Text{"en": "KYC"}, Description: consent.Text{"en": "Verify you."}, DataItems: []consent.ID{"pan"}, Mandatory: true},
	}
	items = map[consent.ID]consent.Text{
		"mobile": {"en": "Mobile number", "hi": "मोबाइल नंबर"},
		"score":  {"en": "Credit bureau score"},
		"pan":    {"en": "PAN"},
	}
	theNotice = consent.Notice{
		ID: "onboarding", Version: 5,
		Purposes:     map[consent.ID]int{"offers": 3, "kyc": 1},
		PurposeOrder: []consent.ID{"offers", "kyc"},
		Links:        consent.NoticeLinks{Withdraw: "https://w", Rights: "https://r", ComplainToBoard: "https://b"},
	}
)

func loadLabels(t *testing.T) map[consent.Language]Labels {
	t.Helper()
	l, err := LoadLabels(filepath.Join(contentDir, "labels.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRenderStandard(t *testing.T) {
	t.Parallel()
	labels := loadLabels(t)
	vars := NoticeVars(fiduciary, theNotice, "", purposes, items, "en", labels["en"])
	out, err := Render(read(t, contentDir+"/notices/en/standard.md"), vars)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# How Acme Lending Pvt Ltd uses your personal data",
		"### Loan offers\n\n- **What it is for:** Send offers by SMS.\n- **Data used:** Mobile number, Credit bureau score\n- **Needed for the service:** No, optional\n- **Valid for:** 365 days\n",
		"### KYC\n\n- **What it is for:** Verify you.\n- **Data used:** PAN\n- **Needed for the service:** Yes\n- **Valid for:** Until you withdraw\n",
		"Data Protection Officer, dpo@acme.example",
		"https://w", "https://r", "https://b",
		"*Notice version 5*\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered text lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "{{") || !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
		t.Fatalf("not fully rendered or not normalised:\n%s", out)
	}
	if i, j := strings.Index(out, "### Loan offers"), strings.Index(out, "### KYC"); i > j {
		t.Fatal("purposes not in notice order")
	}
	if !IsNormalised(out) {
		t.Fatal("Render output is not a fixed point of Normalise")
	}
	if again, _ := Normalise(out + "\n\n  "); HashText(out) != HashText(again) {
		t.Fatal("hash must not depend on trailing whitespace")
	}
}

func TestRenderHindi(t *testing.T) {
	t.Parallel()
	labels := loadLabels(t)
	vars := NoticeVars(fiduciary, theNotice, "", purposes, items, "hi", labels["hi"])
	out, err := Render(read(t, contentDir+"/notices/hi/standard.md"), vars)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "### ऋण ऑफ़र") || !strings.Contains(out, "मोबाइल नंबर, Credit bureau score") || !strings.Contains(out, "365 दिन") {
		t.Fatalf("Hindi labels with English fallback expected:\n%s", out)
	}
}

func TestRenderChildKeepsDisplayPlaceholders(t *testing.T) {
	t.Parallel()
	labels := loadLabels(t)
	tpl := read(t, contentDir+"/notices/en/child.md")
	if _, err := Render(tpl, NoticeVars(fiduciary, theNotice, "", purposes, items, "en", labels["en"])); !errors.Is(err, ErrUnresolved) || !strings.Contains(err.Error(), "verification_method") {
		t.Fatalf("missing verification method must be unresolved, got %v", err)
	}
	out, err := Render(tpl, NoticeVars(fiduciary, theNotice, "DigiLocker", purposes, items, "en", labels["en"]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "We will do this by: DigiLocker") || !strings.Contains(out, "{{child_name}}") {
		t.Fatalf("verification filled, child_name kept:\n%s", out)
	}
	if got := DisplayPlaceholdersIn(out); len(got) != 1 || got[0] != "child_name" {
		t.Fatalf("DisplayPlaceholdersIn = %v", got)
	}
	legacy, err := Render(read(t, contentDir+"/notices/en/legacy.md"), NoticeVars(fiduciary, theNotice, "", purposes, items, "en", labels["en"]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(legacy, "On {{original_consent_date}} you agreed") {
		t.Fatal("original_consent_date must stay verbatim")
	}
	if filled := Fill(legacy, map[string]string{"original_consent_date": "2024-03-01"}); !strings.Contains(filled, "On 2024-03-01 you agreed") || strings.Contains(filled, "{{original_consent_date}}") {
		t.Fatal("Fill")
	}
}

func TestEveryShippedTemplateRenders(t *testing.T) {
	t.Parallel()
	labels := loadLabels(t)
	for _, lang := range consent.Languages {
		l, ok := labels[lang]
		if !ok {
			t.Errorf("labels.yaml lacks %s", lang)
			continue
		}
		vars := NoticeVars(fiduciary, theNotice, "DigiLocker", purposes, items, lang, l)
		for _, name := range []string{"standard", "child", "legacy"} {
			out, err := Render(read(t, filepath.Join(contentDir, "notices", string(lang), name+".md")), vars)
			if err != nil {
				t.Errorf("%s/%s: %v", lang, name, err)
				continue
			}
			for _, ph := range placeholdersIn(out) {
				if Classify(ph) != DisplayTime {
					t.Errorf("%s/%s: %s left in published text", lang, name, ph)
				}
			}
		}
		for _, tpl := range consent.Templates {
			out, err := Render(read(t, filepath.Join(contentDir, "messages", string(lang), tpl+".txt")), MessageVars("Acme", "Loan offers", "https://w"))
			if err != nil {
				t.Errorf("%s/%s: %v", lang, tpl, err)
				continue
			}
			for _, ph := range placeholdersIn(out) {
				if ph != "expiry_date" {
					t.Errorf("%s/%s: %s left in published message", lang, tpl, ph)
				}
			}
			if strings.Count(out, "\n") != 1 {
				t.Errorf("%s/%s: message is not one line", lang, tpl)
			}
		}
	}
}

func placeholdersIn(text string) []string {
	names, _ := Placeholders(text)
	return names
}

func TestPlaceholdersAndSyntax(t *testing.T) {
	t.Parallel()
	names, err := Placeholders("{{a}} {{#purposes}}{{b}}{{a}}{{/purposes}} {{c}}")
	if err != nil || strings.Join(names, ",") != "a,b,c" {
		t.Fatalf("Placeholders = %v, %v", names, err)
	}
	bad := map[string]string{
		"stray open":        "hello {{name",
		"stray close":       "hello }}",
		"single brace":      "a { b",
		"triple":            "{{{name}}}",
		"inverted":          "{{^purposes}}x{{/purposes}}",
		"partial":           "{{>header}}",
		"other section":     "{{#items}}x{{/items}}",
		"unclosed section":  "{{#purposes}}x",
		"double section":    "{{#purposes}}x{{/purposes}}{{#purposes}}y{{/purposes}}",
		"close before open": "{{/purposes}}x{{#purposes}}",
		"upper case name":   "{{Name}}",
	}
	for name, tpl := range bad {
		if _, err := Placeholders(tpl); !errors.Is(err, ErrSyntax) {
			t.Errorf("%s: want ErrSyntax, got %v", name, err)
		}
		if _, err := Render(tpl, Vars{}); !errors.Is(err, ErrSyntax) {
			t.Errorf("%s: Render want ErrSyntax, got %v", name, err)
		}
	}
	if _, err := Render("{{unknown_thing}}", Vars{}); !errors.Is(err, ErrUnresolved) {
		t.Fatalf("unknown placeholder: %v", err)
	}
	if _, err := Render("{{fiduciary_name}}", Vars{}); !errors.Is(err, ErrUnresolved) {
		t.Fatalf("publish-time placeholder without value: %v", err)
	}
	out, err := Render("x {{expiry_date}} {{child_name}}", Vars{})
	if err != nil || out != "x {{expiry_date}} {{child_name}}\n" {
		t.Fatalf("display and event placeholders must survive: %q %v", out, err)
	}
}

func TestRenderSectionExpansion(t *testing.T) {
	t.Parallel()
	tpl := "Top {{a}}\n{{#purposes}}\n- {{purpose_name}} ({{a}})\n{{/purposes}}\nEnd\n"
	vars := Vars{Top: map[string]string{"a": "A"}, Purposes: []map[string]string{{"purpose_name": "P1"}, {"purpose_name": "P2", "a": "shadow"}}}
	out, err := Render(tpl, vars)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Top A\n- P1 (A)\n- P2 (shadow)\nEnd\n"; out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
	inline, err := Render("[{{#purposes}}{{purpose_name}},{{/purposes}}]", vars)
	if err != nil || inline != "[P1,P2,]\n" {
		t.Fatalf("inline section: %q %v", inline, err)
	}
	empty, err := Render("a{{#purposes}}x{{/purposes}}b", Vars{})
	if err != nil || empty != "ab\n" {
		t.Fatalf("empty section: %q %v", empty, err)
	}
}

func TestNormalise(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"", "\n"},
		{"a", "a\n"},
		{"a\n", "a\n"},
		{"a\n\n\n", "a\n"},
		{"\uFEFFa", "a\n"},
		{"\uFEFF\uFEFFa", "a\n"},
		{"a\r\nb\rc", "a\nb\nc\n"},
		{"a  \t\nb\t", "a\nb\n"},
		{"e\u0301", "\u00e9\n"},
		{"  lead\n\n\tmid\n", "  lead\n\n\tmid\n"},
		{"\n\n", "\n"},
	}
	for _, c := range cases {
		if got, err := Normalise(c.in); err != nil || got != c.want {
			t.Errorf("Normalise(%q) = %q, %v, want %q", c.in, got, err, c.want)
		}
		if !IsNormalised(c.want) {
			t.Errorf("Normalise not idempotent for %q", c.in)
		}
	}
}

func TestNormaliseRejectsInvalidUTF8(t *testing.T) {
	t.Parallel()
	if _, err := Normalise("a\xffb"); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("got %v", err)
	}
	if IsNormalised("a\xffb\n") {
		t.Fatal("invalid UTF-8 counts as normalised")
	}
}

func TestHashText(t *testing.T) {
	t.Parallel()
	if got := HashText("hello\n"); got != "sha256:5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03" {
		t.Fatalf("HashText = %s", got)
	}
	if HashText("a\n") == HashText("b\n") {
		t.Fatal("different texts, same hash")
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"fiduciary_name", "contact_name", "contact_email", "notice_version", "withdraw_link", "rights_link", "board_link", "verification_method", "purpose_name", "purpose_description", "data_items", "mandatory", "validity", "link"} {
		if Classify(n) != PublishTime {
			t.Errorf("%s should be publish-time", n)
		}
	}
	if Classify("child_name") != DisplayTime || Classify("original_consent_date") != DisplayTime || Classify("expiry_date") != EventTime || Classify("name") != Unknown {
		t.Fatal("Classify")
	}
}

func TestLabels(t *testing.T) {
	t.Parallel()
	labels := loadLabels(t)
	if len(labels) != len(consent.Languages) {
		t.Fatalf("%d languages, want %d", len(labels), len(consent.Languages))
	}
	en := labels["en"]
	if en.Validity(consent.Validity{}) != "Until you withdraw" || en.Validity(consent.Validity{Years: 2}) != "2 years" || en.Validity(consent.Validity{Months: 6}) != "6 months" || en.Validity(consent.Validity{Days: 30}) != "30 days" {
		t.Fatalf("Validity labels: %+v", en)
	}
	bad := map[string]string{
		"missing key":      "en:\n  mandatory: Yes\n",
		"count without n":  "en:\n  mandatory: Yes\n  optional: No\n  until_withdrawn: U\n  days: days\n  months: \"{{n}} m\"\n  years: \"{{n}} y\"\n",
		"n in plain key":   "en:\n  mandatory: \"{{n}}\"\n  optional: No\n  until_withdrawn: U\n  days: \"{{n}} d\"\n  months: \"{{n}} m\"\n  years: \"{{n}} y\"\n",
		"unknown language": "fr:\n  mandatory: Oui\n  optional: Non\n  until_withdrawn: U\n  days: \"{{n}} j\"\n  months: \"{{n}} m\"\n  years: \"{{n}} a\"\n",
		"no english":       "hi:\n  mandatory: a\n  optional: b\n  until_withdrawn: c\n  days: \"{{n}} d\"\n  months: \"{{n}} m\"\n  years: \"{{n}} y\"\n",
		"extra key":        "en:\n  mandatory: Yes\n  optional: No\n  until_withdrawn: U\n  days: \"{{n}} d\"\n  months: \"{{n}} m\"\n  years: \"{{n}} y\"\n  weeks: \"{{n}} w\"\n",
		"not yaml":         "{{{",
	}
	for name, doc := range bad {
		if _, err := ParseLabels([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOrder(t *testing.T) {
	t.Parallel()
	n := consent.Notice{Purposes: map[consent.ID]int{"b": 1, "a": 2}}
	if got := Order(n); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("fallback order = %v", got)
	}
	n.PurposeOrder = []consent.ID{"b", "a"}
	if got := Order(n); got[0] != "b" {
		t.Fatalf("notice order = %v", got)
	}
}
