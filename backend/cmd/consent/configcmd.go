package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/lattiq/consent/backend/internal/config"
)

func configCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	verb, rest, err := subcommand("config", args, "validate", "publish")
	if err != nil {
		return err
	}
	if verb == "validate" {
		return configValidate(rest, stdout, stderr)
	}
	return configPublish(ctx, rest, stdout, stderr)
}

func configValidate(args []string, stdout, stderr io.Writer) error {
	f := newFlags("config validate", "<file>", "Validate a config file and render every notice and message offline. Exit 1 if anything is wrong.", stderr)
	contentDir := f.str("content-dir", "", "shipped content directory; default is the copy in the binary")
	pos, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	content, err := loadContent(*contentDir)
	if err != nil {
		return err
	}
	bundle, err := render(pos[0], content, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is valid: %d purposes, %d notices\n", pos[0], len(bundle.File.Purposes), len(bundle.File.Notices))
	return nil
}

type publishFlags struct{ server, token, contentDir *string }

func declarePublish(f *flags) publishFlags {
	return publishFlags{
		server:     f.str("server", "", "server base URL, such as http://localhost:8080"),
		token:      f.str("token", "", "OIDC access token of a compliance_owner or administrator"),
		contentDir: f.str("content-dir", "", "shipped content directory; default is the copy in the binary"),
	}
}

func configPublish(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := newFlags("config publish", "<file>", "Render a config file and publish it as the next version. The server validates it again against the version in force.", stderr)
	o := declarePublish(f)
	pos, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	c, err := newRemote(*o.server, *o.token)
	if err != nil {
		return err
	}
	content, err := loadContent(*o.contentDir)
	if err != nil {
		return err
	}
	previous, err := c.currentVersion(ctx)
	if err != nil {
		return err
	}
	bundle, err := render(pos[0], content, previous)
	if err != nil {
		return err
	}
	body, err := publishBody(previous, bundle)
	if err != nil {
		return err
	}
	status, resp, err := c.do(ctx, http.MethodPost, "/v1/config/versions", body)
	if err != nil {
		return err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return problemError(status, resp)
	}
	var v struct {
		Version int    `json:"version"`
		Hash    string `json:"hash"`
	}
	if err := json.Unmarshal(resp, &v); err != nil {
		return err
	}
	if status == http.StatusOK {
		fmt.Fprintf(stdout, "unchanged: version %d (%s) is already in force\n", v.Version, v.Hash)
		return nil
	}
	fmt.Fprintf(stdout, "published version %d (%s)\n", v.Version, v.Hash)
	return nil
}

// currentVersion fetches the version in force, nil when nothing is published yet.
func (c *remote) currentVersion(ctx context.Context) (*config.Version, error) {
	status, body, err := c.do(ctx, http.MethodGet, "/v1/config/versions/current", nil)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusNotFound:
		return nil, nil
	case http.StatusOK:
	default:
		return nil, problemError(status, body)
	}
	var wire struct {
		Version int             `json:"version"`
		Hash    string          `json:"hash"`
		Config  json.RawMessage `json:"config"`
		Notices json.RawMessage `json:"notices"`
		Message json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, err
	}
	var v config.Version
	v.Number = wire.Version
	bundle, err := json.Marshal(map[string]json.RawMessage{"config": wire.Config, "notices": wire.Notices, "messages": wire.Message})
	if err != nil {
		return nil, err
	}
	return &v, json.Unmarshal(bundle, &v.Bundle)
}

// publishBody is the bundle with previous_version added, the shape POST /v1/config/versions takes.
func publishBody(previous *config.Version, bundle *config.Bundle) ([]byte, error) {
	raw, err := json.Marshal(bundle)
	if err != nil {
		return nil, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return nil, err
	}
	n := 0
	if previous != nil {
		n = previous.Number
	}
	members["previous_version"], _ = json.Marshal(n)
	return json.Marshal(members)
}
