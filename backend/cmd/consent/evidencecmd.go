package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"

	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/sign"
)

func evidenceCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	verb, rest, err := subcommand("evidence", args, "export", "verify")
	if err != nil {
		return err
	}
	if verb == "export" {
		return evidenceExport(ctx, rest, stdout, stderr)
	}
	return evidenceVerify(rest, stdout, stderr)
}

type exportFlags struct{ server, token *string }

func declareExport(f *flags) exportFlags {
	return exportFlags{
		server: f.str("server", "", "server base URL"),
		token:  f.str("token", "", "OIDC access token of a compliance_owner, auditor or administrator"),
	}
}

func evidenceExport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := newFlags("evidence export", "<principal>", "Download the signed evidence document for one principal.", stderr)
	o := declareExport(f)
	out := f.String("o", "", "write to this file instead of stdout")
	withChecks := f.Bool("checks", false, "include the check log")
	pos, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	c, err := newRemote(*o.server, *o.token)
	if err != nil {
		return err
	}
	path := "/v1/principals/" + url.PathEscape(pos[0]) + "/evidence"
	if *withChecks {
		path += "?checks=true"
	}
	status, body, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return problemError(status, body)
	}
	if *out != "" {
		return os.WriteFile(*out, body, 0o600)
	}
	_, err = stdout.Write(body)
	return err
}

// evidenceVerify needs no server and no database: the document and the public keys are enough.
func evidenceVerify(args []string, stdout, stderr io.Writer) error {
	f := newFlags("evidence verify", "<file>", "Verify an evidence document offline: signature and key validity, event hashes, chain links and head, notice hashes, and that the artefact matches the events. Exit 1 if any check fails.", stderr)
	jwksFile := f.String("jwks", "", "file holding the server's /v1/jwks response (required)")
	pos, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	if *jwksFile == "" {
		return errors.New("--jwks is required")
	}
	var keys sign.Set
	if err := readJSON(*jwksFile, &keys); err != nil {
		return err
	}
	var doc evidence.Document
	if err := readJSON(pos[0], &doc); err != nil {
		return err
	}
	report := evidence.Verify(&doc, &keys)
	for _, failure := range report.Failures {
		fmt.Fprintf(stdout, "FAIL %s: %s\n", failure.Check, failure.Message)
	}
	if !report.OK {
		return fmt.Errorf("%s failed verification (%d problem(s))", pos[0], len(report.Failures))
	}
	head := "none"
	if doc.Chain.Head != nil {
		head = string(*doc.Chain.Head)
	}
	fmt.Fprintf(stdout, "%s verified: %d events, chain head %s\n", pos[0], len(doc.Events), head)
	return nil
}

// readJSON decodes a file, keeping numbers exact so custom integers canonicalise as signed.
func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
