package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/postgres"
)

type migrateFlags struct{ dbURL, appRole *string }

func declareMigrate(f *flags) migrateFlags {
	return migrateFlags{
		dbURL:   f.str("db-url", "", "Postgres URL of the primary, connecting as the schema owner"),
		appRole: f.str("app-role", postgres.DefaultAppRole, "role the server connects as; granted its table privileges"),
	}
}

func migrate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := newFlags("migrate", "", "Apply database migrations. Run as the schema owner before \"consent serve\".", stderr)
	o := declareMigrate(f)
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	if *o.dbURL == "" {
		return errors.New("--db-url or CONSENT_DB_URL is required")
	}
	n, err := postgres.Migrate(ctx, *o.dbURL, *o.appRole)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "applied %d migration(s)\n", n)
	return nil
}

func openStore(ctx context.Context, url string) (store.Store, error) {
	if url == "" {
		return nil, errors.New("--db-url or CONSENT_DB_URL is required")
	}
	return postgres.Open(ctx, postgres.Options{URL: url})
}

func keysCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	verb, rest, err := subcommand("keys", args, "create", "revoke", "retire")
	if err != nil {
		return err
	}
	switch verb {
	case "create":
		kind, rest, err := subcommand("keys create", rest, "signing", "api")
		if err != nil {
			return err
		}
		if kind == "signing" {
			return createSigningKey(ctx, rest, stdout, stderr)
		}
		return createAPIKey(ctx, rest, stdout, stderr)
	case "revoke":
		return revokeAPIKey(ctx, rest, stdout, stderr)
	}
	return retireSigningKey(ctx, rest, stdout, stderr)
}

func createSigningKey(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := newFlags("keys create signing", "", "Generate an Ed25519 signing key and register its public half. The private key is written to stdout as a PKCS#8 PEM block and is not stored anywhere else: redirect it to a file or a secret.", stderr)
	dbURL := f.str("db-url", "", "Postgres URL of the primary")
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	st, err := openStore(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer st.Close()
	signer, jwk, err := sign.Generate()
	if err != nil {
		return err
	}
	pem, err := sign.Encode(signer)
	if err != nil {
		return err
	}
	pub := signer.Public()
	if err := st.AddSigningKey(ctx, store.SigningKey{KID: signer.KID(), PublicKey: pub, CreatedAt: jwk.CreatedAt}); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "registered signing key %s\n", signer.KID())
	if _, err := stdout.Write(pem); err != nil {
		return fmt.Errorf("write private key (key %s is registered; retire it with \"consent keys retire %[1]s\"): %w", signer.KID(), err)
	}
	return nil
}

type apiKeyFlags struct{ dbURL, system, scopes *string }

func declareAPIKey(f *flags) apiKeyFlags {
	return apiKeyFlags{
		dbURL:  f.str("db-url", "", "Postgres URL of the primary"),
		system: f.str("system", "", "system id the key belongs to (a system in the config)"),
		scopes: f.str("scopes", "", "comma separated scopes: capture, check, feed, read"),
	}
}

func createAPIKey(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := newFlags("keys create api", "", "Create an API key for one system. The key is printed once; only a hash is stored.", stderr)
	o := declareAPIKey(f)
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	if *o.system == "" || *o.scopes == "" {
		return errors.New("--system and --scopes are required")
	}
	key, row, err := auth.NewAPIKey(*o.system, splitList(*o.scopes))
	if err != nil {
		return err
	}
	st, err := openStore(ctx, *o.dbURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.CreateAPIKey(ctx, row); err != nil {
		return err
	}
	fmt.Fprintln(stderr, "key id", row.ID)
	fmt.Fprintln(stdout, key)
	return nil
}

func revokeAPIKey(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := newFlags("keys revoke", "<key id>", "Revoke an API key. Instances stop honouring it within 10 seconds.", stderr)
	dbURL := f.str("db-url", "", "Postgres URL of the primary")
	pos, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	st, err := openStore(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.RevokeAPIKey(ctx, pos[0]); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "revoked", pos[0])
	return nil
}

func retireSigningKey(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := newFlags("keys retire", "<kid>", "Retire a signing key. Documents dated at or after the retirement time no longer verify under it; set --at to the last moment you trust the key.", stderr)
	dbURL := f.str("db-url", "", "Postgres URL of the primary")
	at := f.String("at", "", "retirement time, RFC 3339; default now")
	pos, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	when := time.Now().UTC()
	if *at != "" {
		if when, err = time.Parse(time.RFC3339, *at); err != nil {
			return fmt.Errorf("--at: %w", err)
		}
	}
	st, err := openStore(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.RetireSigningKey(ctx, pos[0], when); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "retired %s at %s\n", pos[0], when.Format(time.RFC3339))
	return nil
}

func checksCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	_, rest, err := subcommand("checks", args, "verify")
	if err != nil {
		return err
	}
	f := newFlags("checks verify", "<YYYY-MM-DD>", "Recompute the digest of one closed UTC day of the check log and compare it with the checks_digest event on the fiduciary chain. Exit 1 on a mismatch or a missing digest.", stderr)
	dbURL := f.str("db-url", "", "Postgres URL (a replica is fine)")
	pos, err := f.parse(rest, 1)
	if err != nil {
		return err
	}
	day, err := time.Parse(time.DateOnly, pos[0])
	if err != nil {
		return fmt.Errorf("day must be YYYY-MM-DD: %w", err)
	}
	st, err := openStore(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer st.Close()
	events, err := st.AllEvents(ctx, consent.FiduciaryChain)
	if err != nil {
		return err
	}
	var anchored *consent.Event
	for i := range events {
		if events[i].Type == consent.ChecksDigest && events[i].Day == pos[0] {
			anchored = &events[i]
		}
	}
	if anchored == nil {
		return fmt.Errorf("no checks_digest event for %s", pos[0])
	}
	got, err := st.DigestDay(ctx, day)
	if err != nil {
		return err
	}
	if anchored.Count == nil || *anchored.Count != got.Count || anchored.Hash != got.Hash {
		return fmt.Errorf("%s does not match its digest: recorded %v rows %s, database holds %d rows %s",
			pos[0], countOf(anchored), anchored.Hash, got.Count, got.Hash)
	}
	fmt.Fprintf(stdout, "%s ok: %d rows, %s\n", pos[0], got.Count, got.Hash)
	return nil
}

func countOf(ev *consent.Event) any {
	if ev.Count == nil {
		return "no"
	}
	return *ev.Count
}

// splitList splits a comma separated flag value and drops blanks.
func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
