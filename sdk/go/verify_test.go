package consent

import (
	"bytes"
	"os"
	"slices"
	"testing"
)

func fixture(t *testing.T) (doc, jwks []byte) {
	t.Helper()
	doc, err := os.ReadFile("../testdata/evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	jwks, err = os.ReadFile("../testdata/jwks.json")
	if err != nil {
		t.Fatal(err)
	}
	return doc, jwks
}

func TestVerifyFixture(t *testing.T) {
	doc, jwks := fixture(t)
	r, err := Verify(doc, jwks)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK {
		t.Fatalf("fixture rejected: %+v", r.Failures)
	}
}

func TestVerifyRejectsOneByteMutation(t *testing.T) {
	doc, jwks := fixture(t)
	head := []byte(`"head": "sha256:`)
	headAt := bytes.Index(doc, head) + len(head)
	for _, tc := range []struct{ name, old, new string }{
		{"event field", `"channel": "app"`, `"channel": "apq"`},
		{"principal", `CUST-0042871`, `CUST-0042872`},
		{"head", string(doc[headAt-len(head) : headAt+1]), string(head) + string(rune('0'+(doc[headAt]-'0'+1)%10))},
		{"exported_at", `2026-10-08T10:03:00+05:30`, `2026-10-08T10:03:01+05:30`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := bytes.Replace(doc, []byte(tc.old), []byte(tc.new), 1)
			if bytes.Equal(mutated, doc) {
				t.Fatalf("fixture has no %q", tc.old)
			}
			if r, err := Verify(mutated, jwks); err == nil && r.OK {
				t.Fatal("mutated document verified")
			}
		})
	}
}

func failedChecks(t *testing.T, doc, jwks []byte) map[string]bool {
	t.Helper()
	r, err := Verify(doc, jwks)
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]bool{}
	for _, f := range r.Failures {
		failed[f.Check] = true
	}
	return failed
}

func TestVerifyReportsTheSixChecksInOrder(t *testing.T) {
	doc, jwks := fixture(t)
	r, err := Verify(doc, jwks)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"signature", "event_hashes", "chain_links", "chain_head", "artefact_signature", "notice_hashes"}
	if !slices.Equal(r.Checks, want) {
		t.Fatalf("checks %v, want %v", r.Checks, want)
	}
}

func TestVerifyArtefactSignatureIsCheckedOnItsOwn(t *testing.T) {
	doc, jwks := fixture(t)
	mutated := bytes.ReplaceAll(doc, []byte(`"config_version": 1,`), []byte(`"config_version": 2,`))
	// The document signature covers the artefact too, so both fail; the artefact's own check must be among them.
	if failed := failedChecks(t, mutated, jwks); !failed["artefact_signature"] {
		t.Fatalf("failed checks %v", failed)
	}
}

func TestVerifyNoticeText(t *testing.T) {
	doc, jwks := fixture(t)
	mutated := bytes.Replace(doc, []byte(`# How Acme Lending`), []byte(`# How Acme Lendinq`), 1)
	if bytes.Equal(mutated, doc) {
		t.Fatal("fixture has no notice heading")
	}
	if failed := failedChecks(t, mutated, jwks); !failed["notice_hashes"] {
		t.Fatalf("failed checks %v", failed)
	}
}

func TestVerifyRejectsEveryByteFlipInSignature(t *testing.T) {
	doc, jwks := fixture(t)
	i := bytes.LastIndex(doc, []byte(`"signature"`))
	for off := i + 15; off < i+40; off++ {
		m := bytes.Clone(doc)
		m[off] ^= 1
		if r, err := Verify(m, jwks); err == nil && r.OK {
			t.Fatalf("flip at %d verified", off)
		}
	}
}

func TestVerifyKeyWindow(t *testing.T) {
	doc, jwks := fixture(t)
	retired := bytes.Replace(jwks, []byte(`"created_at": "2026-10-08T03:30:00Z"`),
		[]byte(`"created_at": "2026-10-08T03:30:00Z", "retired_at": "2026-10-08T04:00:00Z"`), 1)
	if r, _ := Verify(doc, retired); r == nil || r.OK {
		t.Fatal("document dated after key retirement verified")
	}
	late := bytes.Replace(jwks, []byte("2026-10-08T03:30:00Z"), []byte("2026-10-08T04:34:00Z"), 1)
	if r, _ := Verify(doc, late); r == nil || r.OK {
		t.Fatal("document dated before key creation verified")
	}
}

func TestCanonicalize(t *testing.T) {
	got, err := canonicalize([]byte(`{"b": [1, true, null, "é\n"], "a": {"z": -3, "😀": 0}, "é": "x"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"a\":{\"z\":-3,\"\U0001F600\":0},\"b\":[1,true,null,\"é\\n\"],\"é\":\"x\"}"
	if string(got) != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	for _, bad := range []string{`{"a":1.5}`, `{"a":1e3}`, `{"a":9007199254740992}`, `{"a":1,"a":2}`} {
		if _, err := canonicalize([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
