package jcs

import (
	"bytes"
	"encoding/json"
	"testing"
)

// FuzzCanonicalize holds Canonicalize to its contract on arbitrary bytes: no panic, and any
// accepted input yields valid JSON that canonicalises to itself.
func FuzzCanonicalize(f *testing.F) {
	for _, s := range []string{
		`{}`, `[]`, `null`, `{"b":1,"a":[true,false,null]}`, `{"😀":"é","a":"\u0000"}`,
		`{"a":1.5}`, `{"a":9007199254740993}`, `{"a":1,"a":2}`, `"\ud800"`, `-0`, `1e3`, ` [1, 2 ] `,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		out, err := Canonicalize(in)
		if err != nil {
			return
		}
		if !json.Valid(out) {
			t.Fatalf("output is not JSON: %q from %q", out, in)
		}
		again, err := Canonicalize(out)
		if err != nil || !bytes.Equal(again, out) {
			t.Fatalf("not a fixed point: %q then %q (%v)", out, again, err)
		}
	})
}
