package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
)

// versionBody is a config version as the contract shows it: metadata beside the bundle's members.
type versionBody struct {
	Version     int             `json:"version"`
	Hash        consent.Hash    `json:"hash"`
	PublishedAt time.Time       `json:"published_at"`
	PublishedBy string          `json:"published_by"`
	Config      json.RawMessage `json:"config"`
	Notices     json.RawMessage `json:"notices"`
	Messages    json.RawMessage `json:"messages"`
}

func versionOf(v *config.Version) (*versionBody, error) {
	raw, err := json.Marshal(v.Bundle)
	if err != nil {
		return nil, err
	}
	out := &versionBody{Version: v.Number, Hash: v.Hash, PublishedAt: v.PublishedAt, PublishedBy: v.PublishedBy}
	members := struct {
		Config   *json.RawMessage `json:"config"`
		Notices  *json.RawMessage `json:"notices"`
		Messages *json.RawMessage `json:"messages"`
	}{&out.Config, &out.Notices, &out.Messages}
	return out, json.Unmarshal(raw, &members)
}

func (s *Server) listConfigVersions(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	type item struct {
		Version     int          `json:"version"`
		Hash        consent.Hash `json:"hash"`
		PublishedAt time.Time    `json:"published_at"`
		PublishedBy string       `json:"published_by"`
	}
	versions := s.Engine.Config.Versions()
	items := make([]item, len(versions))
	for i, v := range versions {
		items[len(versions)-1-i] = item{v.Number, v.Hash, v.PublishedAt, v.PublishedBy}
	}
	return writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getConfigVersion(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	var v *config.Version
	if raw := r.PathValue("version"); raw == "current" {
		if v = s.Engine.Config.Current(); v == nil {
			return store.ErrNotFound
		}
	} else {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return badRequest("version must be a positive integer or current")
		}
		var ok bool
		if v, ok = s.Engine.Config.Get(n); !ok {
			return store.ErrNotFound
		}
	}
	body, err := versionOf(v)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, body)
}

func (s *Server) publishConfig(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	body, err := readBody(r)
	if err != nil {
		return err
	}
	var head struct {
		PreviousVersion *int `json:"previous_version"`
	}
	if err := decodeLoose(body, &head); err != nil {
		return err
	}
	if head.PreviousVersion == nil || *head.PreviousVersion < 0 {
		return badRequest("previous_version is required: the version the author built against, 0 for the first publish")
	}
	var bundle config.Bundle
	if err := json.Unmarshal(body, &bundle); err != nil {
		return failure(http.StatusUnprocessableEntity, ProblemConfigInvalid, "",
			config.Finding{Path: "/config", Message: jsonDetail(err)})
	}
	same, err := s.Engine.Unchanged(bundle)
	if err != nil {
		return err
	}
	if same != nil {
		out, err := versionOf(same)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, out)
	}
	v, findings, err := s.Engine.Publish(r.Context(), c, *head.PreviousVersion, bundle)
	if err != nil {
		return err
	}
	if len(findings) > 0 {
		errs := make([]any, len(findings))
		for i, f := range findings {
			errs[i] = f
		}
		return failure(http.StatusUnprocessableEntity, ProblemConfigInvalid, "", errs...)
	}
	s.Metrics.event(consent.ConfigPublished)
	out, err := versionOf(v)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, out)
}

func (s *Server) renderNotice(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	q := r.URL.Query()
	lang := consent.Language(q.Get("lang"))
	if !consent.ValidLanguage(lang) {
		return badRequest("lang is required and must be one of the 23 supported languages")
	}
	var version int
	if raw := q.Get("version"); raw != "" {
		var err error
		if version, err = strconv.Atoi(raw); err != nil || version < 1 {
			return badRequest("version must be a positive integer")
		}
	}
	view, err := s.Engine.RenderNotice(consent.ID(r.PathValue("notice")), lang, version)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, view)
}

// signingKeys is the published key set, retired keys included.
func (s *Server) signingKeys(ctx context.Context) (*sign.Set, error) {
	keys, err := s.Store.SigningKeys(ctx)
	if err != nil {
		return nil, err
	}
	set := &sign.Set{Keys: make([]sign.JWK, len(keys))}
	for i, k := range keys {
		set.Keys[i] = sign.PublicJWK(ed25519.PublicKey(k.PublicKey), k.CreatedAt, optTime(k.RetiredAt))
	}
	return set, nil
}

func (s *Server) getJWKS(w http.ResponseWriter, r *http.Request) {
	set, err := s.signingKeys(r.Context())
	if err == nil {
		err = writeJSON(w, http.StatusOK, set)
	}
	if err != nil {
		s.fail(w, r, err)
	}
}
