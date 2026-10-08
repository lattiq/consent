package consent

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The checks Verify runs, in the order a Report lists them.
const (
	CheckSignature         = "signature"
	CheckEventHashes       = "event_hashes"
	CheckChainLinks        = "chain_links"
	CheckChainHead         = "chain_head"
	CheckArtefactSignature = "artefact_signature"
	CheckNoticeHashes      = "notice_hashes"
)

var checks = []string{CheckSignature, CheckEventHashes, CheckChainLinks, CheckChainHead, CheckArtefactSignature, CheckNoticeHashes}

// Failure is one failed verification step. Check is one of the Check constants.
type Failure struct {
	Check   string
	Message string
	EventID string
}

// Report is the result of Verify. OK is true when Failures is empty. Checks lists every check
// that ran, in order.
type Report struct {
	OK       bool
	Checks   []string
	Failures []Failure
}

type jwk struct {
	Kty       string     `json:"kty"`
	Crv       string     `json:"crv"`
	Kid       string     `json:"kid"`
	X         string     `json:"x"`
	CreatedAt time.Time  `json:"created_at"`
	RetiredAt *time.Time `json:"retired_at"`
}

type noticeText struct {
	NoticeRef
	Text string `json:"text"`
}

type evidenceDoc struct {
	Schema     string          `json:"schema"`
	ExportedAt time.Time       `json:"exported_at"`
	Principal  string          `json:"principal"`
	Chain      Chain           `json:"chain"`
	Notices    []noticeText    `json:"notices"`
	Events     []Event         `json:"events"`
	Artefact   json.RawMessage `json:"artefact"`
	Signature  string          `json:"signature"`
}

var b64url = base64.RawURLEncoding

// Verify checks an evidence export offline against the server's key set (the body of
// GET /v1/jwks), running the six checks of design section 11 in the order of Report.Checks.
// Notice hashes are sha256 over the UTF-8 text as given. Deriving the artefact from the events
// is server-side: use `consent evidence verify` or POST /v1/evidence/verify.
//
// The error is non-nil only when the inputs cannot be read as JSON. A document that fails
// a check yields a Report with OK false.
func Verify(document, jwks []byte) (*Report, error) {
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(jwks, &set); err != nil {
		return nil, fmt.Errorf("consent: jwks: %w", err)
	}
	var doc evidenceDoc
	if err := json.Unmarshal(document, &doc); err != nil {
		return nil, fmt.Errorf("consent: evidence: %w", err)
	}
	var members struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(document, &members); err != nil {
		return nil, fmt.Errorf("consent: evidence: %w", err)
	}
	v := &verifier{keys: set.Keys}
	if doc.Schema != "consent-evidence/1" {
		v.fail(CheckSignature, "", "schema %q is not consent-evidence/1", doc.Schema)
	}
	v.signature(CheckSignature, document, doc.Signature, doc.ExportedAt)
	hashes := v.eventHashes(&doc, members.Events)
	v.chainLinks(&doc, hashes)
	var art Artefact
	artErr := json.Unmarshal(doc.Artefact, &art)
	v.chainHead(&doc, hashes, art.Chain, artErr == nil)
	if artErr != nil {
		v.fail(CheckArtefactSignature, "", "artefact: %v", artErr)
	} else {
		v.signature(CheckArtefactSignature, doc.Artefact, art.Signature, art.AsOf)
	}
	v.noticeHashes(&doc)
	return &Report{OK: len(v.failures) == 0, Checks: checks, Failures: v.failures}, nil
}

type verifier struct {
	keys     []jwk
	failures []Failure
}

func (v *verifier) fail(check, eventID, format string, args ...any) {
	v.failures = append(v.failures, Failure{Check: check, EventID: eventID, Message: fmt.Sprintf(format, args...)})
}

// eventHashes checks position, principal and hash of every event and returns the hashes.
func (v *verifier) eventHashes(doc *evidenceDoc, raw []json.RawMessage) []string {
	hashes := make([]string, len(doc.Events))
	for i, ev := range doc.Events {
		if ev.N != int64(i+1) {
			v.fail(CheckEventHashes, ev.ID, "event at position %d carries n = %d", i+1, ev.N)
		}
		if ev.Principal != doc.Principal {
			v.fail(CheckEventHashes, ev.ID, "event belongs to principal %q", ev.Principal)
		}
		h, err := hashJSON(raw[i])
		if err != nil {
			v.fail(CheckEventHashes, ev.ID, "%v", err)
		}
		hashes[i] = h
	}
	return hashes
}

func (v *verifier) chainLinks(doc *evidenceDoc, hashes []string) {
	for i, ev := range doc.Events {
		switch {
		case i == 0 && ev.Prev != nil:
			v.fail(CheckChainLinks, ev.ID, "first event carries prev")
		case i > 0 && (ev.Prev == nil || *ev.Prev != hashes[i-1]):
			v.fail(CheckChainLinks, ev.ID, "prev does not match the hash of event %d", i)
		}
	}
}

// chainHead checks the count and head against the events, and the artefact's chain against the document's.
func (v *verifier) chainHead(doc *evidenceDoc, hashes []string, artefact Chain, haveArtefact bool) {
	if doc.Chain.N != int64(len(doc.Events)) {
		v.fail(CheckChainHead, "", "chain.n is %d but the document holds %d events", doc.Chain.N, len(doc.Events))
	}
	switch {
	case len(hashes) == 0 && doc.Chain.Head != nil:
		v.fail(CheckChainHead, "", "head set on an empty chain")
	case len(hashes) > 0 && (doc.Chain.Head == nil || *doc.Chain.Head != hashes[len(hashes)-1]):
		v.fail(CheckChainHead, "", "head does not match the hash of the last event")
	}
	if haveArtefact && (artefact.N != doc.Chain.N || !sameString(artefact.Head, doc.Chain.Head)) {
		v.fail(CheckChainHead, "", "artefact chain differs from the document chain")
	}
}

// noticeHashes checks every notice text hashes to its claim and every event's notice is among them.
func (v *verifier) noticeHashes(doc *evidenceDoc) {
	for _, n := range doc.Notices {
		if sha256Hash([]byte(n.Text)) != n.Hash {
			v.fail(CheckNoticeHashes, "", "notice %s version %d (%s) does not hash to %s", n.ID, n.Version, n.Language, n.Hash)
		}
	}
	for _, ev := range doc.Events {
		ref := ev.Notice
		if ref == nil {
			continue
		}
		found := slices.ContainsFunc(doc.Notices, func(n noticeText) bool {
			return n.ID == ref.ID && n.Version == ref.Version && n.Language == ref.Language && n.Hash == ref.Hash &&
				(ref.PrivacyPolicyHash == "" || n.PrivacyPolicyHash == ref.PrivacyPolicyHash)
		})
		if !found {
			v.fail(CheckNoticeHashes, ev.ID, "event references notice %s version %d (%s) %s, which the document does not carry", ref.ID, ref.Version, ref.Language, ref.Hash)
		}
	}
}

// signature verifies the detached JWS over the canonical form of the object without its
// "signature" member, and that at lies within the key's validity window.
func (v *verifier) signature(check string, object []byte, jws string, at time.Time) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(object, &members); err != nil {
		v.fail(check, "", "%v", err)
		return
	}
	delete(members, "signature")
	unsigned, err := json.Marshal(members)
	if err != nil {
		v.fail(check, "", "%v", err)
		return
	}
	payload, err := canonicalize(unsigned)
	if err != nil {
		v.fail(check, "", "canonicalise: %v", err)
		return
	}
	if err := verifyJWS(v.keys, jws, payload, at); err != nil {
		v.fail(check, "", "%v", err)
	}
}

func verifyJWS(keys []jwk, jws string, payload []byte, at time.Time) error {
	parts := strings.Split(jws, ".")
	if len(parts) != 3 || parts[1] != "" {
		return fmt.Errorf("not a detached compact JWS")
	}
	raw, err := b64url.DecodeString(parts[0])
	if err != nil {
		return fmt.Errorf("header encoding: %v", err)
	}
	var hdr struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		B64  *bool    `json:"b64"`
		Crit []string `json:"crit"`
	}
	if err := json.Unmarshal(raw, &hdr); err != nil {
		return fmt.Errorf("header json: %v", err)
	}
	switch {
	case hdr.Alg != "EdDSA":
		return fmt.Errorf("alg %q, want EdDSA", hdr.Alg)
	case hdr.B64 == nil || *hdr.B64:
		return fmt.Errorf("b64 must be false")
	case !slices.Equal(hdr.Crit, []string{"b64"}):
		return fmt.Errorf(`crit must be ["b64"]`)
	}
	i := slices.IndexFunc(keys, func(k jwk) bool { return k.Kid == hdr.Kid })
	if i < 0 {
		return fmt.Errorf("unknown kid %q", hdr.Kid)
	}
	k := keys[i]
	if at.Before(k.CreatedAt) || (k.RetiredAt != nil && !at.Before(*k.RetiredAt)) {
		return fmt.Errorf("key %q not valid at %s", k.Kid, at.UTC().Format(time.RFC3339))
	}
	pub, err := b64url.DecodeString(k.X)
	if err != nil || len(pub) != ed25519.PublicKeySize || k.Kty != "OKP" || k.Crv != "Ed25519" {
		return fmt.Errorf("key %q is not an Ed25519 public key", k.Kid)
	}
	sig, err := b64url.DecodeString(parts[2])
	if err != nil {
		return fmt.Errorf("signature encoding: %v", err)
	}
	input := append([]byte(parts[0]+"."), payload...)
	if !ed25519.Verify(pub, input, sig) {
		return fmt.Errorf("signature does not verify under key %q", k.Kid)
	}
	return nil
}

func hashJSON(raw []byte) (string, error) {
	canon, err := canonicalize(raw)
	if err != nil {
		return "", fmt.Errorf("canonicalise: %v", err)
	}
	return sha256Hash(canon), nil
}

func sha256Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func sameString(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
