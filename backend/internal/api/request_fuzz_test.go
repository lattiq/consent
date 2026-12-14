package api

import (
	"encoding/json"
	"testing"

	"github.com/lattiq/consent/backend/internal/evidence"
)

// FuzzDecodeCapture drives the strict request decoder with the capture body. Anything it accepts
// must marshal back, and anything else must be a 400 problem, never a panic or a 500.
func FuzzDecodeCapture(f *testing.F) {
	for _, s := range []string{
		`{"principal":"C1","channel":"web","method":"checkbox","choices":[{"purpose":"p","choice":"accept"}]}`,
		`{"choices":[{"preselected":true}],"custom":{"a":1,"b":[1,{"c":null}]}}`,
		`{"principal":1}`, `{} {}`, `[`, ``, `{"unknown":1}`, `{"import":{"original_at":"x"}}`, `{"child_or_ward":"yes"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		for _, fn := range []func([]byte, any) error{decode, decodeLoose} {
			var req captureRequest
			err := fn(body, &req)
			if err == nil {
				if _, merr := json.Marshal(req); merr != nil {
					t.Fatalf("accepted body does not marshal: %v", merr)
				}
				continue
			}
			if he, ok := err.(*httpError); !ok || he.Status != 400 {
				t.Fatalf("error %v is not a 400 problem", err)
			}
		}
		var doc evidence.Document
		_ = decodeLoose(body, &doc)
	})
}
