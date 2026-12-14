package sign

// Key material handling. The private key is a PEM file or an environment
// variable and never enters the database; only the public JWK is stored in
// signing_keys. [design §11, ADR-0003]

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

const pemType = "PRIVATE KEY"

// KID derives the key id: lowercase hex of the first 8 bytes of sha256(pub).
func KID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// PublicJWK builds the JWK entry for pub. [RFC 8037 §2]
func PublicJWK(pub ed25519.PublicKey, createdAt time.Time, retiredAt *time.Time) JWK {
	return JWK{
		Kty:       "OKP",
		Crv:       "Ed25519",
		Kid:       KID(pub),
		X:         b64url.EncodeToString(pub),
		Alg:       "EdDSA",
		Use:       "sig",
		CreatedAt: createdAt,
		RetiredAt: retiredAt,
	}
}

// Encode serializes the private key as a PEM "PRIVATE KEY" block holding PKCS#8.
func Encode(s *Local) ([]byte, error) {
	if s == nil || len(s.key) != ed25519.PrivateKeySize {
		return nil, errors.New("sign: missing or malformed private key")
	}
	der, err := x509.MarshalPKCS8PrivateKey(s.key)
	if err != nil {
		return nil, fmt.Errorf("sign: marshal private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemType, Bytes: der}), nil
}

// Decode parses a PEM "PRIVATE KEY" block holding a PKCS#8 Ed25519 key and
// derives the KID from its public half. Other key types are rejected.
func Decode(data []byte) (*Local, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(string(data))))
	if block == nil || block.Type != pemType {
		return nil, fmt.Errorf("sign: no PEM %q block found", pemType)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("sign: parse PKCS#8 key: %w", err)
	}
	priv, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("sign: key is %T, want Ed25519", key)
	}
	return NewLocal(priv)
}

// Load reads a PEM private key file. The key stays outside the database. On Unix it refuses a
// file that other users can read or write; group access is allowed for Kubernetes fsGroup mounts.
func Load(path string) (*Local, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("sign: read key file: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o007 != 0 {
		return nil, fmt.Errorf("sign: key file %s has mode %04o and is open to other users; run chmod 640 or stricter on it", path, info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("sign: read key file: %w", err)
	}
	return Decode(data)
}

// FromEnv reads the PEM private key from the environment variable name.
// Newlines may be literal or the two characters `\n`.
func FromEnv(name string) (*Local, error) {
	v := os.Getenv(name)
	if strings.TrimSpace(v) == "" {
		return nil, fmt.Errorf("sign: environment variable %s is empty or unset", name)
	}
	return Decode([]byte(strings.ReplaceAll(v, `\n`, "\n")))
}

// Open loads the signer a --signing-key-uri names: file://<path> reads a PEM file (see Load),
// env://<NAME> reads a PEM environment variable (see FromEnv). Further schemes, such as a KMS,
// are added here by returning another Signer.
func Open(uri string) (Signer, error) {
	scheme, ref, ok := strings.Cut(uri, "://")
	if !ok || ref == "" {
		return nil, fmt.Errorf("sign: signing key URI %q is not <scheme>://<reference> (schemes: file, env)", uri)
	}
	switch scheme {
	case "file":
		return Load(ref)
	case "env":
		return FromEnv(ref)
	}
	return nil, fmt.Errorf("sign: unknown signing key URI scheme %q (schemes: file, env)", scheme)
}
