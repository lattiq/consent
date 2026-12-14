package evidence_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/sign"
)

// FuzzVerify mutates a real export. Verify must not panic on any document the JSON decoder
// accepts, and must report every check it ran.
func FuzzVerify(f *testing.F) {
	doc, err := os.ReadFile("../../../sdk/testdata/evidence.json")
	if err != nil {
		f.Fatal(err)
	}
	raw, err := os.ReadFile("../../../sdk/testdata/jwks.json")
	if err != nil {
		f.Fatal(err)
	}
	var keys sign.Set
	if err := json.Unmarshal(raw, &keys); err != nil {
		f.Fatal(err)
	}
	var seed evidence.Document
	if err := json.Unmarshal(doc, &seed); err != nil {
		f.Fatal(err)
	}
	if r := evidence.Verify(&seed, &keys); !r.OK {
		f.Fatalf("seed export does not verify: %+v", r.Failures)
	}
	f.Add(doc)
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var d evidence.Document
		if json.Unmarshal(data, &d) != nil {
			return
		}
		r := evidence.Verify(&d, &keys)
		if len(r.Checks) != len(evidence.Checks) {
			t.Fatalf("report lists %d checks", len(r.Checks))
		}
		if r.OK != (len(r.Failures) == 0) {
			t.Fatal("ok disagrees with failures")
		}
	})
}
