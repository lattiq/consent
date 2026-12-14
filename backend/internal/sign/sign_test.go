package sign

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	rfcSeed   = "nWGxne_9WmC6hEr0kuwsxERJxWl7MmkZcDusAxyuf2A"
	rfcPub    = "11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"
	rfcInput  = "eyJhbGciOiJFZERTQSJ9.RXhhbXBsZSBvZiBFZDI1NTE5IHNpZ25pbmc"
	rfcSig    = "hgyY0il_MGCjP0JzlnLWG1PPOt7-09PGcvMg3AIbQR6dWbhijcNR4ki4iylGjg5BhVsPt9g7sVvpAr_MuM0KAg"
	k1Header  = "eyJhbGciOiJFZERTQSIsImtpZCI6ImsxIiwiYjY0IjpmYWxzZSwiY3JpdCI6WyJiNjQiXX0"
	fixedSig  = "2uAWHjaGydFeBWt2G2r-dlsLfnZMgUUoeAOhjjQvYlYfLKK8jSg3ZvdujXgBZ2OCbDghQ4kcHV93MeLjmFpDCg"
	fixedBody = `{"a":1}`
)

func rfcKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	seed, err := b64url.DecodeString(rfcSeed)
	if err != nil {
		t.Fatal(err)
	}
	return ed25519.NewKeyFromSeed(seed)
}

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestRFC8037KeyImport(t *testing.T) {
	t.Parallel()
	key := rfcKey(t)
	if got := b64url.EncodeToString(key.Public().(ed25519.PublicKey)); got != rfcPub {
		t.Fatalf("public key = %s, want %s", got, rfcPub)
	}
	if got := b64url.EncodeToString(ed25519.Sign(key, []byte(rfcInput))); got != rfcSig {
		t.Fatalf("signature = %s, want %s", got, rfcSig)
	}
}

func TestSignFixedVector(t *testing.T) {
	t.Parallel()
	key := rfcKey(t)
	s := &Local{kid: "k1", key: key}
	got, err := s.Sign([]byte(fixedBody))
	if err != nil {
		t.Fatal(err)
	}
	sig := b64url.EncodeToString(ed25519.Sign(key, []byte(k1Header+"."+fixedBody)))
	if want := k1Header + ".." + sig; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got != k1Header+".."+fixedSig {
		t.Fatalf("hard-coded vector drifted: %s", got)
	}
}

func TestSignRejectsBadKey(t *testing.T) {
	t.Parallel()
	for _, s := range []*Local{nil, {kid: "x"}, {kid: "x", key: make(ed25519.PrivateKey, 5)}} {
		if _, err := s.Sign([]byte("p")); err == nil {
			t.Errorf("Sign(%+v) succeeded", s)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	s, jwk, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	set := &Set{Keys: []JWK{jwk}}
	payload := []byte(`{"doc":"x"}`)
	jws, err := s.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	at := jwk.CreatedAt.Add(time.Hour)
	if err := set.Verify(jws, payload, at); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := set.Verify(jws, []byte(`{"doc":"y"}`), at); !errors.Is(err, ErrSignature) {
		t.Errorf("mutated payload: %v", err)
	}
	parts := strings.Split(jws, ".")
	flip := []byte(parts[2])
	flip[0] ^= 1
	bad := parts[0] + ".." + string(flip)
	if err := set.Verify(bad, payload, at); !errors.Is(err, ErrSignature) {
		t.Errorf("mutated signature: %v", err)
	}
	if err := (&Set{}).Verify(jws, payload, at); !errors.Is(err, ErrSignature) {
		t.Errorf("unknown kid: %v", err)
	}
}

func TestVerifyRejectsMalformed(t *testing.T) {
	t.Parallel()
	s, jwk, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	set := &Set{Keys: []JWK{jwk}}
	payload := []byte("p")
	at := jwk.CreatedAt.Add(time.Hour)
	forge := func(header string) string {
		hb := b64url.EncodeToString([]byte(header))
		return hb + ".." + b64url.EncodeToString(ed25519.Sign(s.key, signingInput(hb, payload)))
	}
	kid := jwk.Kid
	cases := map[string]string{
		"b64 true":     forge(`{"alg":"EdDSA","kid":"` + kid + `","b64":true,"crit":["b64"]}`),
		"b64 absent":   forge(`{"alg":"EdDSA","kid":"` + kid + `","crit":["b64"]}`),
		"crit missing": forge(`{"alg":"EdDSA","kid":"` + kid + `","b64":false}`),
		"crit extra":   forge(`{"alg":"EdDSA","kid":"` + kid + `","b64":false,"crit":["b64","x"]}`),
		"alg none":     forge(`{"alg":"none","kid":"` + kid + `","b64":false,"crit":["b64"]}`),
		"two parts":    "a.b",
		"attached":     "a.b.c",
		"bad header":   "!!!..AAAA",
		"not json":     b64url.EncodeToString([]byte("x")) + "..AAAA",
	}
	for name, jws := range cases {
		if err := set.Verify(jws, payload, at); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: got %v, want ErrSignature", name, err)
		}
	}
}

func TestVerifyRejectsBadPublicKey(t *testing.T) {
	t.Parallel()
	s, jwk, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	jws, _ := s.Sign([]byte("p"))
	jwk.X = b64url.EncodeToString([]byte("short"))
	err = (&Set{Keys: []JWK{jwk}}).Verify(jws, []byte("p"), jwk.CreatedAt)
	if !errors.Is(err, ErrSignature) {
		t.Fatalf("got %v", err)
	}
}

func TestVerifyAcceptsPaddedX(t *testing.T) {
	t.Parallel()
	s, jwk, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	jwk.X += "="
	jws, _ := s.Sign([]byte("p"))
	if err := (&Set{Keys: []JWK{jwk}}).Verify(jws, []byte("p"), jwk.CreatedAt); err != nil {
		t.Fatal(err)
	}
}

func TestValidityWindow(t *testing.T) {
	t.Parallel()
	s, jwk, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	retired := t0.Add(48 * time.Hour)
	jwk.CreatedAt, jwk.RetiredAt = t0, &retired
	set := &Set{Keys: []JWK{jwk}}
	payload := []byte("doc")
	jws, _ := s.Sign(payload)

	cases := []struct {
		name string
		at   time.Time
		ok   bool
	}{
		{"before created", t0.Add(-time.Second), false},
		{"at created", t0, true},
		{"before retired", retired.Add(-time.Second), true},
		{"at retired", retired, false},
		{"after retired", retired.Add(time.Hour), false},
	}
	for _, c := range cases {
		err := set.Verify(jws, payload, c.at)
		if c.ok && err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if !c.ok && !errors.Is(err, ErrKeyNotValidAt) {
			t.Errorf("%s: got %v, want ErrKeyNotValidAt", c.name, err)
		}
	}
}

func TestRotation(t *testing.T) {
	t.Parallel()
	oldS, oldJWK, _ := Generate()
	newS, newJWK, _ := Generate()
	rot := t0.Add(24 * time.Hour)
	oldJWK.CreatedAt, oldJWK.RetiredAt = t0, &rot
	newJWK.CreatedAt = rot
	set := &Set{Keys: []JWK{oldJWK, newJWK}}

	p := []byte("doc")
	oldSig, _ := oldS.Sign(p)
	newSig, _ := newS.Sign(p)
	before, after := rot.Add(-time.Minute), rot.Add(time.Minute)

	if err := set.Verify(oldSig, p, before); err != nil {
		t.Errorf("old key before rotation: %v", err)
	}
	if err := set.Verify(oldSig, p, after); !errors.Is(err, ErrKeyNotValidAt) {
		t.Errorf("old key after rotation: %v", err)
	}
	if err := set.Verify(newSig, p, after); err != nil {
		t.Errorf("new key after rotation: %v", err)
	}
	if err := set.Verify(newSig, p, before); !errors.Is(err, ErrKeyNotValidAt) {
		t.Errorf("new key before rotation: %v", err)
	}
}

func TestEncodeDecode(t *testing.T) {
	t.Parallel()
	s, _, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	pemBytes, err := Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(append([]byte("\n  "), append(pemBytes, "\n\n"...)...))
	if err != nil {
		t.Fatal(err)
	}
	if got.KID() != s.KID() || !got.key.Equal(s.key) {
		t.Fatal("round trip changed key")
	}
	path := filepath.Join(t.TempDir(), "k.pem")
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || loaded.KID() != s.KID() {
		t.Fatalf("Load: %v", err)
	}
	if _, err := Load(path + ".missing"); err == nil {
		t.Error("Load of missing file succeeded")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "open to other users") {
			t.Errorf("Load of a world-readable key file: %v", err)
		}
	}
	if _, err := Encode(nil); err == nil {
		t.Error("Encode(nil) succeeded")
	}
}

func TestDecodeRejects(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk8 := func(k any) []byte {
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	cases := map[string][]byte{
		"rsa":        pk8(rsaKey),
		"ecdsa":      pk8(ecKey),
		"garbage":    []byte("not a key"),
		"empty":      nil,
		"bad body":   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("junk")}),
		"wrong type": pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte("junk")}),
	}
	for name, data := range cases {
		if _, err := Decode(data); err == nil {
			t.Errorf("%s: Decode succeeded", name)
		}
	}
}

func TestFromEnv(t *testing.T) {
	s, _, _ := Generate()
	pemBytes, _ := Encode(s)
	const name = "SIGN_TEST_KEY"

	t.Setenv(name, string(pemBytes))
	if got, err := FromEnv(name); err != nil || got.KID() != s.KID() {
		t.Errorf("literal newlines: %v", err)
	}
	t.Setenv(name, strings.ReplaceAll(strings.TrimSpace(string(pemBytes)), "\n", `\n`))
	if got, err := FromEnv(name); err != nil || got.KID() != s.KID() {
		t.Errorf("escaped newlines: %v", err)
	}
	t.Setenv(name, "")
	if _, err := FromEnv(name); err == nil || !strings.Contains(err.Error(), name) {
		t.Errorf("empty: got %v, want error naming %s", err, name)
	}
}

func TestKID(t *testing.T) {
	t.Parallel()
	pub := rfcKey(t).Public().(ed25519.PublicKey)
	kid := KID(pub)
	if len(kid) != 16 || kid != strings.ToLower(kid) || strings.Trim(kid, "0123456789abcdef") != "" {
		t.Fatalf("kid %q is not 16 lowercase hex chars", kid)
	}
	if KID(pub) != kid {
		t.Error("KID not stable")
	}
}

func TestPublicJWKJSON(t *testing.T) {
	t.Parallel()
	pub := rfcKey(t).Public().(ed25519.PublicKey)
	raw, err := json.Marshal(PublicJWK(pub, t0, nil))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"kty": "OKP", "crv": "Ed25519", "kid": KID(pub), "x": rfcPub,
		"alg": "EdDSA", "use": "sig", "created_at": "2026-01-01T00:00:00Z",
	}
	if len(m) != len(want) {
		t.Fatalf("fields = %v", m)
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
	retired := t0.Add(time.Hour)
	raw, _ = json.Marshal(PublicJWK(pub, t0, &retired))
	if !strings.Contains(string(raw), `"retired_at":"2026-01-01T01:00:00Z"`) {
		t.Errorf("retired_at missing: %s", raw)
	}
}

func TestLocalKeepsTheKeyOutOfLogsAndFormatting(t *testing.T) {
	t.Parallel()
	s, _, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "signer", s)
	if !strings.Contains(buf.String(), `"signer":"`+s.KID()+`"`) {
		t.Errorf("log = %s", buf.String())
	}
	if got := fmt.Sprint(s); got != "sign.Local{kid:"+s.KID()+"}" {
		t.Errorf("String = %s", got)
	}
}
