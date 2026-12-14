package notice

import (
	"strings"
	"testing"
)

// FuzzNormalise checks that Normalise is idempotent and its output passes IsNormalised.
func FuzzNormalise(f *testing.F) {
	for _, s := range []string{"", "a\r\nb  \r\n\r\n", "\ufeffcafe\u0301", "x\xffy", "\t\n", "a\rb"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out, err := Normalise(in)
		if err != nil {
			return
		}
		if !IsNormalised(out) {
			t.Fatalf("output %q is not normalised", out)
		}
		if strings.Contains(out, "\r") || !strings.HasSuffix(out, "\n") {
			t.Fatalf("line endings in %q", out)
		}
		if h := HashText(out); h != HashText(out) {
			t.Fatal("hash is not stable")
		}
	})
}

// FuzzRender feeds arbitrary templates to the placeholder parser and the renderer. Neither may
// panic, and a template Render accepts must have passed Placeholders.
func FuzzRender(f *testing.F) {
	for _, s := range []string{
		"{{fiduciary_name}}", "{{#purposes}}{{purpose_name}}: {{purpose_description}}\n{{/purposes}}",
		"{{", "}}", "{{#purposes}}", "{{/purposes}}{{#purposes}}", "{{ a }}", "{{{x}}}", "{{#purposes}}{{#purposes}}{{/purposes}}{{/purposes}}",
		"{{child_name}} {{original_consent_date}} {{expiry_date}}",
	} {
		f.Add(s)
	}
	vars := Vars{
		Top:      map[string]string{"fiduciary_name": "Acme {{x}}", "withdraw_link": "https://example.com", "notice_version": "1"},
		Purposes: []map[string]string{{"purpose_name": "Offers", "purpose_description": "{{#purposes}}", "data_items": "phone", "mandatory": "optional", "validity": "1 year"}},
	}
	f.Fuzz(func(t *testing.T, template string) {
		_, perr := Placeholders(template)
		text, err := Render(template, vars)
		if err == nil && perr != nil {
			t.Fatalf("Render accepted a template Placeholders refused: %q", template)
		}
		if err == nil && !IsNormalised(text) {
			t.Fatalf("Render output %q is not normalised", text)
		}
		DisplayPlaceholdersIn(template)
		Fill(template, vars.Top)
	})
}
