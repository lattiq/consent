package config

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// FuzzConfigDecode feeds arbitrary documents to the config decoder and validator. Findings are
// the expected way to reject input; a panic is a bug.
func FuzzConfigDecode(f *testing.F) {
	ex, err := Load(filepath.Join(exampleDir, "config.yaml"))
	if err != nil {
		f.Fatal(err)
	}
	seed, err := json.Marshal(ex)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)
	for _, s := range []string{`{}`, `[]`, `null`, `{"purposes":[{}]}`, `{"purposes":"x"}`, `{"notices":[{"text":{"en":"../x"}}]}`, `{"policy":{"grace_days":-1}}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var file File
		if err := file.UnmarshalJSON(data); err != nil {
			return
		}
		Validate(&file, nil)
		if _, err := json.Marshal(file); err != nil {
			t.Fatalf("decoded config does not marshal: %v", err)
		}
	})
}
