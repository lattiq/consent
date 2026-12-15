// Command devidp is a development identity provider. It serves OIDC discovery and a JWKS on
// the loopback interface and prints one access token, so a local server started with
// --oidc-issuer can be called with a staff role.
//
// DEVELOPMENT ONLY. The signing key is generated at start and lives in memory, nobody logs in,
// and anyone on this machine can read the token it prints. Never point a real deployment at it.
package main

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

var roles = []string{"administrator", "compliance_owner", "operator", "auditor"}

func main() {
	if err := run(); err != nil {
		slog.Error("devidp", "error", err)
		os.Exit(1)
	}
}

func run() error {
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, `devidp: a development identity provider for the Consent Lifecycle Manager.
DEVELOPMENT ONLY. Do not use it in production: it has no login, and the token it prints is
valid for anyone who can reach this machine.

It serves OIDC discovery and a JWKS on 127.0.0.1 and prints one access token on stdout.
Start the server with:  --oidc-issuer http://127.0.0.1:<port> --oidc-audience <audience>

`)
		flag.PrintDefaults()
	}
	port := flag.Int("port", 8084, "port to listen on, on 127.0.0.1 only")
	audience := flag.String("audience", "consent-dev", "audience the token is issued for; give the server the same --oidc-audience")
	role := flag.String("role", "compliance_owner", "staff role in the token: administrator, compliance_owner, operator or auditor")
	subject := flag.String("subject", "dev-staff", "subject (staff identity) in the token")
	ttl := flag.Duration("ttl", 8*time.Hour, "how long the token is valid")
	flag.Parse()
	if !slices.Contains(roles, *role) {
		return fmt.Errorf("--role must be one of %v", roles)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		return err
	}
	issuer := "http://" + ln.Addr().String()

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "jwks_uri": issuer + "/keys",
			"authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "dev", Algorithm: "RS256", Use: "sig"}}})
	})

	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "dev"))
	if err != nil {
		return err
	}
	now := time.Now()
	claims := jwt.Claims{Issuer: issuer, Subject: *subject, Audience: jwt.Audience{*audience}, IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(*ttl))}
	token, err := jwt.Signed(signer).Claims(claims).Claims(map[string]any{"roles": []string{*role}}).Serialize()
	if err != nil {
		return err
	}

	fmt.Println(token)
	slog.Info("devidp (DEVELOPMENT ONLY): token above is valid", "issuer", issuer, "audience", *audience, "role", *role, "ttl", ttl.String())
	return http.Serve(ln, mux)
}
