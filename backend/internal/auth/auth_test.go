package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/auth/authtest"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/memstore"
)

func request(token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func newKey(t *testing.T, st *memstore.Store, system string, scopes ...string) string {
	t.Helper()
	key, row, err := NewAPIKey(system, scopes)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAPIKey(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestAPIKeys(t *testing.T) {
	st := memstore.New()
	a := &Authenticator{Keys: st}
	key := newKey(t, st, "sms-campaigns", ScopeFeed, ScopeRead)
	ctx := context.Background()

	c, err := a.Authorize(ctx, request(key), []string{ScopeFeed}, nil)
	if err != nil || c.System != "sms-campaigns" || c.Subject != "" || !slices.Contains(c.Scopes, ScopeFeed) {
		t.Fatalf("valid key: %+v, %v", c, err)
	}
	if _, err := a.Authorize(ctx, request(key), []string{ScopeCapture}, []string{RoleAdministrator}); !errors.Is(err, engine.ErrForbidden) {
		t.Errorf("wrong scope: %v, want forbidden", err)
	}
	for name, token := range map[string]string{
		"missing":      "",
		"unknown id":   "ck_0123456789abcdef_" + key[len(key)-64:],
		"wrong secret": key[:len(key)-1] + "x",
		"malformed":    "ck_onlyone",
		"not a jwt":    "abc.def.ghi",
	} {
		if _, err := a.Authorize(ctx, request(token), []string{ScopeFeed}, nil); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: %v, want unauthorized", name, err)
		}
	}
}

func TestKeyCacheAndRevocation(t *testing.T) {
	st := memstore.New()
	now := time.Now()
	a := &Authenticator{Keys: st, Now: func() time.Time { return now }}
	key := newKey(t, st, "los", ScopeCheck)
	id, _, _ := parseAPIKey(key)
	ctx := context.Background()
	if _, err := a.Authorize(ctx, request(key), []string{ScopeCheck}, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeAPIKey(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authorize(ctx, request(key), []string{ScopeCheck}, nil); err != nil {
		t.Errorf("within the cache window a revoked key still works on this instance: %v", err)
	}
	now = now.Add(KeyCacheTTL + time.Second)
	if _, err := a.Authorize(ctx, request(key), []string{ScopeCheck}, nil); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("after the cache window: %v, want unauthorized", err)
	}
}

type failingKeys struct{ store.Keys }

func (failingKeys) APIKey(context.Context, string, []byte) (*store.APIKey, error) {
	return nil, errors.New("connection refused")
}

func TestStorageErrorIsNotUnauthorized(t *testing.T) {
	a := &Authenticator{Keys: failingKeys{}}
	_, err := a.Authorize(context.Background(), request("ck_aa_bb"), []string{ScopeCheck}, nil)
	if err == nil || errors.Is(err, ErrUnauthorized) {
		t.Errorf("got %v, want the storage error", err)
	}
}

func TestNewAPIKeyRejects(t *testing.T) {
	for name, tc := range map[string]struct {
		system string
		scopes []string
	}{
		"bad system":    {"Not A System", []string{ScopeFeed}},
		"no scopes":     {"los", nil},
		"unknown scope": {"los", []string{"admin"}},
	} {
		if _, _, err := NewAPIKey(tc.system, tc.scopes); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	key, row, err := NewAPIKey("los", []string{ScopeCheck})
	if err != nil {
		t.Fatal(err)
	}
	if len(row.SecretHash) != 32 || row.System != "los" || len(key) != len("ck_")+16+1+64 {
		t.Errorf("row %+v key %q", row, key)
	}
}

func TestStaffTokens(t *testing.T) {
	idp := authtest.New(t, "consent")
	st := memstore.New()
	a := &Authenticator{Keys: st, OIDC: &OIDC{Issuer: idp.URL, Audience: "consent", RolesClaim: "realm_access.roles"}}
	ctx := context.Background()

	token := idp.Token(t, "alice", map[string]any{"realm_access": map[string]any{"roles": []string{RoleOperator, "unrelated"}}})
	c, err := a.Authorize(ctx, request(token), nil, []string{RoleOperator})
	if err != nil || c.Subject != "alice" || c.System != "" || !slices.Equal(c.Roles, []string{RoleOperator}) {
		t.Fatalf("operator: %+v, %v", c, err)
	}
	if _, err := a.Authorize(ctx, request(token), nil, []string{RoleComplianceOwner}); !errors.Is(err, engine.ErrForbidden) {
		t.Errorf("wrong role: %v, want forbidden", err)
	}
	noRoles := idp.Token(t, "bob", nil)
	if _, err := a.Authorize(ctx, request(noRoles), nil, []string{RoleAuditor}); !errors.Is(err, engine.ErrForbidden) {
		t.Errorf("token without roles: %v, want forbidden", err)
	}
	if _, err := a.Authorize(ctx, request(token+"x"), nil, []string{RoleOperator}); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("tampered token: %v, want unauthorized", err)
	}

	other := authtest.New(t, "consent")
	if _, err := a.Authorize(ctx, request(other.Token(t, "mallory", map[string]any{"realm_access": map[string]any{"roles": []string{RoleAdministrator}}})), nil, Roles); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("token from another issuer: %v, want unauthorized", err)
	}
	wrongAud := authtest.New(t, "someone-else")
	a2 := &Authenticator{Keys: st, OIDC: &OIDC{Issuer: wrongAud.URL, Audience: "consent", RolesClaim: "roles"}}
	if _, err := a2.Authorize(ctx, request(wrongAud.Token(t, "eve", map[string]any{"roles": []string{RoleAdministrator}})), nil, Roles); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("wrong audience: %v, want unauthorized", err)
	}
}

func TestStaffDisabledWithoutOIDC(t *testing.T) {
	a := &Authenticator{Keys: memstore.New()}
	if _, err := a.Authorize(context.Background(), request("eyJ.a.b"), nil, Roles); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("got %v, want unauthorized", err)
	}
}

func TestClaimStrings(t *testing.T) {
	claims := map[string]any{"roles": []any{"a", "b", 3}, "scope": "x y", "nest": map[string]any{"r": []any{"c"}}}
	for claim, want := range map[string][]string{"roles": {"a", "b"}, "scope": {"x", "y"}, "nest.r": {"c"}, "missing": nil, "nest.r.deep": nil} {
		if got := claimStrings(claims, claim); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", claim, got, want)
		}
	}
}

func TestStaffTokenForAnotherAudienceIsRejected(t *testing.T) {
	idp := authtest.New(t, "consent")
	token := idp.Token(t, "alice", map[string]any{"roles": []string{RoleAdministrator}})
	ctx := context.Background()
	for audience, want := range map[string]error{"consent": nil, "billing": ErrUnauthorized} {
		a := &Authenticator{Keys: memstore.New(), OIDC: &OIDC{Issuer: idp.URL, Audience: audience, RolesClaim: "roles"}}
		if _, err := a.Authorize(ctx, request(token), nil, Roles); !errors.Is(err, want) {
			t.Errorf("audience %q: %v, want %v", audience, err, want)
		}
	}
}

func TestOIDCNeedsAnAudience(t *testing.T) {
	idp := authtest.New(t, "consent")
	token := idp.Token(t, "alice", map[string]any{"roles": []string{RoleAdministrator}})
	o := &OIDC{Issuer: idp.URL, RolesClaim: "roles"}
	if o.Validate() == nil {
		t.Error("Validate accepted an empty audience")
	}
	a := &Authenticator{Keys: memstore.New(), OIDC: o}
	if c, err := a.Authorize(context.Background(), request(token), nil, Roles); err == nil || errors.Is(err, ErrUnauthorized) {
		t.Errorf("a token was checked without an audience: %+v, %v", c, err)
	}
}

func TestStalledDiscoveryDoesNotBlockAPIKeys(t *testing.T) {
	stall := make(chan struct{})
	idp := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stall }))
	defer idp.Close()
	defer close(stall)
	st := memstore.New()
	key := newKey(t, st, "los", ScopeCheck)
	a := &Authenticator{Keys: st, OIDC: &OIDC{Issuer: idp.URL, Audience: "consent", RolesClaim: "roles"}}

	staff := make(chan error, 1)
	go func() {
		_, err := a.Authorize(context.Background(), request("eyJ.a.b"), nil, Roles)
		staff <- err
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	if _, err := a.Authorize(context.Background(), request(key), []string{ScopeCheck}, nil); err != nil || time.Since(start) > time.Second {
		t.Errorf("API key waited on discovery: %v after %v", err, time.Since(start))
	}
	select {
	case err := <-staff:
		if !errors.Is(err, ErrIdentityProvider) {
			t.Errorf("stalled discovery: %v, want identity provider unavailable", err)
		}
	case <-time.After(DiscoveryTimeout + 3*time.Second):
		t.Fatal("discovery was not bounded")
	}
}
