package notice

import "testing"

func FuzzParseLabels(f *testing.F) {
	f.Add([]byte("en:\n  mandatory: Required\n  optional: Optional\n  until_withdrawn: Until withdrawn\n  days: \"{{n}} days\"\n  months: \"{{n}} months\"\n  years: \"{{n}} years\"\n"))
	f.Add([]byte("{}"))
	f.Add([]byte("en: [1"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseLabels(data)
	})
}
