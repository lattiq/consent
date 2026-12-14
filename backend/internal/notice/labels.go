package notice

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/lattiq/consent/backend/internal/consent"
)

// LoadLabels reads content/labels.yaml: one top-level key per language, each with exactly
// mandatory, optional, until_withdrawn, days, months and years; the last three carry {{n}}.
func LoadLabels(path string) (map[consent.Language]Labels, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	labels, err := ParseLabels(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return labels, nil
}

// ParseLabels decodes and checks the labels document.
func ParseLabels(data []byte) (map[consent.Language]Labels, error) {
	var raw map[consent.Language]map[string]string
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make(map[consent.Language]Labels, len(raw))
	for lang, m := range raw {
		if !consent.ValidLanguage(lang) {
			return nil, fmt.Errorf("labels: unknown language %q", lang)
		}
		l, err := labelsFrom(m)
		if err != nil {
			return nil, fmt.Errorf("labels: %s: %w", lang, err)
		}
		out[lang] = l
	}
	if _, ok := out[consent.English]; !ok {
		return nil, fmt.Errorf("labels: English is required")
	}
	return out, nil
}

func labelsFrom(m map[string]string) (Labels, error) {
	keys := []string{"mandatory", "optional", "until_withdrawn", "days", "months", "years"}
	var vals [6]string
	for i, k := range keys {
		v, ok := m[k]
		if !ok || strings.TrimSpace(v) == "" {
			return Labels{}, fmt.Errorf("missing %s", k)
		}
		if counted := i >= 3; counted != strings.Contains(v, "{{n}}") {
			return Labels{}, fmt.Errorf("%s must %scontain {{n}}", k, map[bool]string{true: "", false: "not "}[counted])
		}
		vals[i] = v
	}
	for k := range m {
		if !slices.Contains(keys, k) {
			return Labels{}, fmt.Errorf("unexpected key %s", k)
		}
	}
	return Labels{Mandatory: vals[0], Optional: vals[1], UntilWithdrawn: vals[2], Days: vals[3], Months: vals[4], Years: vals[5]}, nil
}
