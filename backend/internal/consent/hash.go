package consent

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/lattiq/consent/backend/internal/jcs"
)

// EventHash is sha256 over jcs.Marshal of the event document. [design section 5, ADR-0003]
func EventHash(ev Event) (Hash, error) {
	canon, err := jcs.Marshal(ev)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return Hash("sha256:" + hex.EncodeToString(sum[:])), nil
}

// SameHash reports whether a and b are both absent or both equal.
func SameHash(a, b *Hash) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
