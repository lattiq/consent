// Package sign produces and verifies detached compact JWS (RFC 7515 with
// RFC 7797 unencoded payload) using Ed25519, and serves the public keys as a
// JWK set. The payload is always jcs.Marshal of the document without its
// "signature" member.
package sign

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

var b64url = base64.RawURLEncoding

// protectedHeader is the JWS protected header. Field order fixes the
// serialized bytes, which are covered by the signature. [RFC 7515 §4, RFC 7797 §6]
type protectedHeader struct {
	Alg  string   `json:"alg"`
	Kid  string   `json:"kid"`
	B64  bool     `json:"b64"`
	Crit []string `json:"crit"`
}

// signingInput returns ASCII(BASE64URL(header)) || "." || payload, with the
// payload as raw bytes. [RFC 7797 §3]
func signingInput(headerB64 string, payload []byte) []byte {
	in := make([]byte, 0, len(headerB64)+1+len(payload))
	in = append(in, headerB64...)
	in = append(in, '.')
	return append(in, payload...)
}

var (
	// ErrSignature is returned when a signature does not verify.
	ErrSignature = errors.New("sign: signature invalid")
	// ErrKeyNotValidAt is returned when the document's date is outside the key's validity window.
	ErrKeyNotValidAt = errors.New("sign: key not valid at document date")
)

// Signer signs evidence documents. The server holds one active signer. Local is the
// implementation for a key the process can read; a KMS or HSM backed signer implements the
// same three methods and never exposes its private key.
type Signer interface {
	// KID is the id of the key, as listed in the JWK set.
	KID() string
	// Public is the verification half of the key.
	Public() ed25519.PublicKey
	// Sign returns the detached JWS "<protected>..<signature>" over payload.
	Sign(payload []byte) (string, error)
}

// Local is a Signer holding an Ed25519 private key in memory.
type Local struct {
	kid string
	key ed25519.PrivateKey
}

var _ Signer = (*Local)(nil)

// NewLocal wraps key and derives its kid.
func NewLocal(key ed25519.PrivateKey) (*Local, error) {
	if len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("sign: missing or malformed private key")
	}
	return &Local{kid: KID(key.Public().(ed25519.PublicKey)), key: key}, nil
}

// KID implements Signer.
func (s *Local) KID() string { return s.kid }

// Public implements Signer.
func (s *Local) Public() ed25519.PublicKey { return s.key.Public().(ed25519.PublicKey) }

// LogValue keeps the key out of logs: only the kid is shown.
func (s *Local) LogValue() slog.Value {
	if s == nil {
		return slog.StringValue("<nil>")
	}
	return slog.StringValue(s.kid)
}

// String keeps the key out of fmt output.
func (s *Local) String() string { return "sign.Local{kid:" + s.KID() + "}" }

// Sign implements Signer. The protected header is
// {"alg":"EdDSA","kid":KID,"b64":false,"crit":["b64"]}. The signature is Ed25519 over the
// RFC 7797 §3 signing input. [RFC 8037 §3.1]
func (s *Local) Sign(payload []byte) (string, error) {
	if s == nil || len(s.key) != ed25519.PrivateKeySize {
		return "", errors.New("sign: missing or malformed private key")
	}
	h, err := json.Marshal(protectedHeader{Alg: "EdDSA", Kid: s.kid, B64: false, Crit: []string{"b64"}})
	if err != nil {
		return "", fmt.Errorf("sign: marshal header: %w", err)
	}
	hb := b64url.EncodeToString(h)
	sig := ed25519.Sign(s.key, signingInput(hb, payload))
	return hb + ".." + b64url.EncodeToString(sig), nil
}

// JWK is one public key in the set with its validity window. [ADR-0003]
type JWK struct {
	Kty       string     `json:"kty"` // OKP
	Crv       string     `json:"crv"` // Ed25519
	Kid       string     `json:"kid"`
	X         string     `json:"x"`   // base64url public key
	Alg       string     `json:"alg"` // EdDSA
	Use       string     `json:"use"` // sig
	CreatedAt time.Time  `json:"created_at"`
	RetiredAt *time.Time `json:"retired_at,omitempty"`
}

// Set is a JWK set. Retired keys stay in the set so documents dated before
// retirement keep verifying; nothing dated after does.
type Set struct {
	Keys []JWK `json:"keys"`
}

// Verify checks a detached JWS over payload against the set, selecting by kid, and
// that at (the document's as_of or exported_at) lies in [created_at, retired_at).
// Failures wrap ErrSignature or ErrKeyNotValidAt.
func (s *Set) Verify(jws string, payload []byte, at time.Time) error {
	parts := strings.Split(jws, ".")
	if len(parts) != 3 || parts[1] != "" {
		return fmt.Errorf("%w: not a detached compact JWS", ErrSignature)
	}
	hdr, err := parseHeader(parts[0])
	if err != nil {
		return err
	}
	i := slices.IndexFunc(s.Keys, func(k JWK) bool { return k.Kid == hdr.Kid })
	if i < 0 {
		return fmt.Errorf("%w: unknown kid %q", ErrSignature, hdr.Kid)
	}
	k := s.Keys[i]
	if !k.validAt(at) {
		return fmt.Errorf("%w: kid %q at %s", ErrKeyNotValidAt, k.Kid, at.UTC().Format(time.RFC3339))
	}
	pub, err := k.publicKey()
	if err != nil {
		return err
	}
	sig, err := b64url.DecodeString(strings.TrimRight(parts[2], "="))
	if err != nil {
		// %v, not %w, for the decoder errors in this file: callers match ErrSignature only, and
		// the decoder's own error type is not part of the contract.
		return fmt.Errorf("%w: signature encoding: %v", ErrSignature, err)
	}
	if !ed25519.Verify(pub, signingInput(parts[0], payload), sig) {
		return fmt.Errorf("%w: kid %q", ErrSignature, k.Kid)
	}
	return nil
}

// parseHeader decodes the protected header and enforces alg=EdDSA, b64=false
// and crit=["b64"]. [RFC 7797 §6, RFC 7515 §4.1.11]
func parseHeader(part string) (protectedHeader, error) {
	var hdr protectedHeader
	raw, err := b64url.DecodeString(part)
	if err != nil {
		return hdr, fmt.Errorf("%w: header encoding: %v", ErrSignature, err)
	}
	var w struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		B64  *bool    `json:"b64"`
		Crit []string `json:"crit"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return hdr, fmt.Errorf("%w: header json: %v", ErrSignature, err)
	}
	switch {
	case w.Alg != "EdDSA":
		return hdr, fmt.Errorf("%w: alg %q, want EdDSA", ErrSignature, w.Alg)
	case w.B64 == nil || *w.B64:
		return hdr, fmt.Errorf("%w: b64 must be false", ErrSignature)
	case !slices.Equal(w.Crit, []string{"b64"}):
		return hdr, fmt.Errorf("%w: crit must be [\"b64\"]", ErrSignature)
	}
	return protectedHeader{Alg: w.Alg, Kid: w.Kid, Crit: w.Crit}, nil
}

// validAt reports whether at lies in [CreatedAt, RetiredAt).
func (k JWK) validAt(at time.Time) bool {
	return !at.Before(k.CreatedAt) && (k.RetiredAt == nil || at.Before(*k.RetiredAt))
}

// publicKey decodes X as a 32-byte Ed25519 key. [RFC 8037 §2]
func (k JWK) publicKey() (ed25519.PublicKey, error) {
	x, err := b64url.DecodeString(strings.TrimRight(k.X, "="))
	if err != nil || len(x) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: kid %q has a malformed public key", ErrSignature, k.Kid)
	}
	return ed25519.PublicKey(x), nil
}

// Generate creates a new key pair and its kid.
func Generate() (*Local, JWK, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, JWK{}, fmt.Errorf("sign: generate key: %w", err)
	}
	return &Local{kid: KID(pub), key: priv}, PublicJWK(pub, time.Now().UTC(), nil), nil
}
