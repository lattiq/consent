// Package auth resolves bearer credentials: system API keys (ck_<id>_<secret>)
// and staff OIDC tokens with roles. [design section 13]
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/store"
)

// Scopes an API key may hold.
const (
	ScopeCapture = "capture"
	ScopeCheck   = "check"
	ScopeFeed    = "feed"
	ScopeRead    = "read"
)

// Staff roles from the OIDC roles claim.
const (
	RoleAdministrator   = "administrator"
	RoleComplianceOwner = "compliance_owner"
	RoleOperator        = "operator"
	RoleAuditor         = "auditor"
)

// Scopes and Roles list every valid value, for validation and help text.
var (
	Scopes = []string{ScopeCapture, ScopeCheck, ScopeFeed, ScopeRead}
	Roles  = []string{RoleAdministrator, RoleComplianceOwner, RoleOperator, RoleAuditor}
)

// KeyCacheTTL bounds how long a revoked key keeps working on an instance that cached it.
const KeyCacheTTL = 10 * time.Second

// DiscoveryTimeout bounds one attempt to fetch the identity provider's configuration.
const DiscoveryTimeout = 5 * time.Second

var (
	// ErrUnauthorized is a missing or invalid credential.
	ErrUnauthorized = errors.New("auth: unauthorized")
	// ErrIdentityProvider means the identity provider's configuration could not be fetched.
	ErrIdentityProvider = errors.New("auth: identity provider unavailable")
)

// OIDC configures staff token verification.
type OIDC struct {
	Issuer   string
	Audience string
	// RolesClaim names the claim holding the roles: a JSON array of strings or a space separated
	// string. A dotted name such as "realm_access.roles" descends into nested objects.
	RolesClaim string
}

// Validate rejects a configuration that would accept tokens minted for another application.
func (o *OIDC) Validate() error {
	if o.Issuer == "" {
		return errors.New("auth: oidc needs an issuer")
	}
	if o.Audience == "" {
		return errors.New("auth: oidc needs an audience; tokens are accepted only when issued for it")
	}
	return nil
}

// Authenticator resolves requests to callers. API keys are cached in process for KeyCacheTTL.
// Staff tokens are verified against the issuer's JWKS, discovered on first use so the server
// can start while the identity provider is down.
type Authenticator struct {
	Keys store.Keys
	OIDC *OIDC // nil disables staff auth
	Now  func() time.Time

	mu    sync.Mutex // guards cache
	cache map[[32]byte]cachedKey

	verifierMu sync.Mutex // guards verifier; held during discovery so API key requests never wait on it
	verifier   *oidc.IDTokenVerifier
}

type cachedKey struct {
	system  consent.ID
	scopes  []string
	expires time.Time
}

func (a *Authenticator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// Authorize resolves the Authorization header and admits the caller if it holds any of scopes
// (system key) or any of roles (staff token). It returns ErrUnauthorized for a missing or
// invalid credential, engine.ErrForbidden for a valid credential without access, and any other
// error when a dependency (database, identity provider) is unavailable.
func (a *Authenticator) Authorize(ctx context.Context, r *http.Request, scopes, roles []string) (engine.Caller, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return engine.Caller{}, ErrUnauthorized
	}
	var (
		c   engine.Caller
		err error
	)
	if strings.HasPrefix(token, "ck_") {
		c, err = a.apiKey(ctx, token)
	} else {
		c, err = a.staff(ctx, token)
	}
	if err != nil {
		return engine.Caller{}, err
	}
	if !slices.ContainsFunc(c.Scopes, func(s string) bool { return slices.Contains(scopes, s) }) &&
		!slices.ContainsFunc(c.Roles, func(s string) bool { return slices.Contains(roles, s) }) {
		return engine.Caller{}, engine.ErrForbidden
	}
	return c, nil
}

func (a *Authenticator) apiKey(ctx context.Context, token string) (engine.Caller, error) {
	id, secret, ok := parseAPIKey(token)
	if !ok {
		return engine.Caller{}, ErrUnauthorized
	}
	hash := sha256.Sum256([]byte(secret))
	cacheKey := sha256.Sum256([]byte(id + "_" + secret))
	now := a.now()
	a.mu.Lock()
	k, hit := a.cache[cacheKey]
	a.mu.Unlock()
	if !hit || !now.Before(k.expires) {
		row, err := a.Keys.APIKey(ctx, id, hash[:])
		if errors.Is(err, store.ErrNotFound) {
			return engine.Caller{}, ErrUnauthorized
		}
		if err != nil {
			return engine.Caller{}, err
		}
		k = cachedKey{system: row.System, scopes: row.Scopes, expires: now.Add(KeyCacheTTL)}
		a.mu.Lock()
		if a.cache == nil || len(a.cache) > 4096 {
			a.cache = map[[32]byte]cachedKey{}
		}
		a.cache[cacheKey] = k
		a.mu.Unlock()
	}
	return engine.Caller{System: k.system, Scopes: k.scopes}, nil
}

// parseAPIKey splits "ck_<id>_<secret>"; ids and secrets are hex, so they hold no underscore.
func parseAPIKey(token string) (id, secret string, ok bool) {
	parts := strings.Split(token, "_")
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func (a *Authenticator) staff(ctx context.Context, token string) (engine.Caller, error) {
	if a.OIDC == nil {
		return engine.Caller{}, ErrUnauthorized
	}
	if err := a.OIDC.Validate(); err != nil {
		return engine.Caller{}, err
	}
	v, err := a.tokenVerifier(ctx)
	if err != nil {
		return engine.Caller{}, fmt.Errorf("%w: %w", ErrIdentityProvider, err)
	}
	idt, err := v.Verify(ctx, token)
	if err != nil {
		return engine.Caller{}, ErrUnauthorized
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil || idt.Subject == "" {
		return engine.Caller{}, ErrUnauthorized
	}
	var roles []string
	for _, role := range claimStrings(claims, a.OIDC.RolesClaim) {
		if slices.Contains(Roles, role) {
			roles = append(roles, role)
		}
	}
	return engine.Caller{Subject: idt.Subject, Roles: roles}, nil
}

func (a *Authenticator) tokenVerifier(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	a.verifierMu.Lock()
	defer a.verifierMu.Unlock()
	if a.verifier != nil {
		return a.verifier, nil
	}
	ctx, cancel := context.WithTimeout(ctx, DiscoveryTimeout)
	defer cancel()
	p, err := oidc.NewProvider(ctx, a.OIDC.Issuer)
	if err != nil {
		return nil, err
	}
	a.verifier = p.Verifier(&oidc.Config{ClientID: a.OIDC.Audience})
	return a.verifier, nil
}

// claimStrings reads the named claim as a list of strings.
func claimStrings(claims map[string]any, name string) []string {
	var v any = claims
	for _, part := range strings.Split(name, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		if v, ok = m[part]; !ok {
			return nil
		}
	}
	switch v := v.(type) {
	case string:
		return strings.Fields(v)
	case []any:
		var out []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// NewAPIKey generates "ck_<id>_<secret>" and the row to store; only sha256(secret) is kept.
func NewAPIKey(system string, scopes []string) (plaintext string, row store.APIKey, err error) {
	if !consent.ValidID(system) {
		return "", store.APIKey{}, fmt.Errorf("auth: system %q is not a valid id", system)
	}
	if len(scopes) == 0 {
		return "", store.APIKey{}, errors.New("auth: a key needs at least one scope")
	}
	for _, s := range scopes {
		if !slices.Contains(Scopes, s) {
			return "", store.APIKey{}, fmt.Errorf("auth: unknown scope %q (want %s)", s, strings.Join(Scopes, ", "))
		}
	}
	var raw [8 + 32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", store.APIKey{}, err
	}
	id, secret := hex.EncodeToString(raw[:8]), hex.EncodeToString(raw[8:])
	hash := sha256.Sum256([]byte(secret))
	return "ck_" + id + "_" + secret, store.APIKey{ID: id, System: consent.ID(system), SecretHash: hash[:], Scopes: scopes}, nil
}
