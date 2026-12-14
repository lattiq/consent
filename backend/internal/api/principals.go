package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/store"
)

func (s *Server) getArtefact(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	principal, err := principalParam(r)
	if err != nil {
		return err
	}
	a, err := s.Engine.Artefact(r.Context(), principal)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, a)
}

type page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	principal, err := principalParam(r)
	if err != nil {
		return err
	}
	limit, err := limitParam(r)
	if err != nil {
		return err
	}
	var after int64
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		if after, err = strconv.ParseInt(cursor, 10, 64); err != nil || after < 0 {
			return badRequest("cursor is not one this server issued")
		}
	}
	// One extra row tells whether another page follows.
	events, err := s.Engine.History(r.Context(), principal, after, limit+1)
	if err != nil {
		return err
	}
	out := page[consent.Event]{Items: events}
	if len(events) > limit {
		out.Items = events[:limit]
		next := strconv.FormatInt(events[limit-1].N, 10)
		out.NextCursor = &next
	}
	if out.Items == nil {
		out.Items = []consent.Event{}
	}
	return writeJSON(w, http.StatusOK, out)
}

type checkRecord struct {
	At      time.Time      `json:"at"`
	System  consent.ID     `json:"system"`
	Purpose consent.ID     `json:"purpose"`
	Valid   bool           `json:"valid"`
	Reason  consent.Reason `json:"reason,omitempty"`
}

func (s *Server) listChecks(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	principal, err := principalParam(r)
	if err != nil {
		return err
	}
	limit, err := limitParam(r)
	if err != nil {
		return err
	}
	from, err := timeParam(r, "from")
	if err != nil {
		return err
	}
	to, err := timeParam(r, "to")
	if err != nil {
		return err
	}
	cursor := r.URL.Query().Get("cursor")
	if cursor != "" && !validCheckCursor(cursor) {
		return badRequest("cursor is not one this server issued")
	}
	records, next, err := s.Store.ChecksOf(r.Context(), principal, from, to, cursor, limit)
	if err != nil {
		return err
	}
	out := page[checkRecord]{Items: make([]checkRecord, len(records))}
	for i, rec := range records {
		out.Items[i] = checkRecord{At: rec.At, System: rec.System, Purpose: rec.Purpose, Valid: rec.Valid, Reason: rec.Reason}
	}
	if next != "" {
		out.NextCursor = &next
	}
	return writeJSON(w, http.StatusOK, out)
}

// validCheckCursor mirrors the store's cursor shape, "<RFC 3339>|<system>|<purpose>", so a forged
// cursor is a 400 rather than a storage error.
func validCheckCursor(cursor string) bool {
	parts := strings.SplitN(cursor, "|", 3)
	if len(parts) != 3 {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, parts[0])
	return err == nil
}

type principalItem struct {
	Principal      string        `json:"principal"`
	State          consent.State `json:"state"`
	PurposeVersion int           `json:"purpose_version"`
	GraceEnds      *time.Time    `json:"grace_ends,omitempty"`
	Expires        *time.Time    `json:"expires,omitempty"`
}

func (s *Server) listPrincipals(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	q := r.URL.Query()
	cur := s.Engine.Config.Current()
	if cur == nil {
		return engine.ErrNotReady
	}
	purpose := consent.ID(q.Get("purpose"))
	if _, ok := cur.Bundle.File.Purpose(purpose); !ok {
		return &engine.ErrBadRequest{Code: engine.InvalidPurposeUnknown, Message: "purpose " + string(purpose)}
	}
	state := consent.State(q.Get("state"))
	switch state {
	case "", consent.Active, consent.StateSuperseded, consent.StateExpired, consent.StateDeclined, consent.StateWithdrawn:
	case consent.NeverAsked:
		return badRequest("never_asked is not listable: principals without a row are not listed")
	default:
		return badRequest("state must be active, superseded, expired, declined or withdrawn")
	}
	pending, err := boolParam(r, "notice_pending")
	if err != nil {
		return err
	}
	stale, err := boolParam(r, "stale_notice")
	if err != nil {
		return err
	}
	limit, err := limitParam(r)
	if err != nil {
		return err
	}
	rows, next, asOf, err := s.Store.ListConsents(r.Context(), store.ListFilter{
		Purpose: purpose, State: state, SupersededBelow: s.Engine.Config.SupersededBelow(purpose), NoticePending: pending, StaleNotice: stale,
	}, q.Get("cursor"), limit)
	if err != nil {
		return err
	}
	items := make([]principalItem, len(rows))
	for i := range rows {
		d := consent.Derive(&rows[i], cur.Bundle.File.Policy, s.Engine.Config, asOf)
		items[i] = principalItem{Principal: rows[i].Principal, State: d.State, PurposeVersion: rows[i].PurposeVersion,
			GraceEnds: optTime(d.GraceEnds), Expires: optTime(d.ExpiresAt)}
	}
	out := struct {
		AsOf       time.Time       `json:"as_of"`
		Items      []principalItem `json:"items"`
		NextCursor *string         `json:"next_cursor"`
	}{AsOf: asOf, Items: items}
	if next != "" {
		out.NextCursor = &next
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *Server) exportEvidence(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	principal, err := principalParam(r)
	if err != nil {
		return err
	}
	withChecks, err := boolParam(r, "checks")
	if err != nil {
		return err
	}
	ctx := r.Context()
	a, err := s.Engine.Artefact(ctx, principal)
	if err != nil {
		return err
	}
	events, err := s.Store.AllEvents(ctx, principal)
	if err != nil {
		return err
	}
	var checks []store.CheckRecord
	if withChecks != nil && *withChecks {
		for cursor := ""; ; {
			var batch []store.CheckRecord
			if batch, cursor, err = s.Store.ChecksOf(ctx, principal, time.Time{}, time.Time{}, cursor, maxLimit); err != nil {
				return err
			}
			checks = append(checks, batch...)
			if cursor == "" {
				break
			}
		}
	}
	doc, err := evidence.Export(a, events, s.Engine.Config.Versions(), checks)
	if err != nil {
		return err
	}
	if err := evidence.Sign(doc, s.Engine.Signer); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, doc)
}

func (s *Server) verifyEvidence(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	var doc evidence.Document
	body, err := readBody(r)
	if err != nil {
		return err
	}
	if err := decodeLoose(body, &doc); err != nil {
		return err
	}
	keys, err := s.signingKeys(r.Context())
	if err != nil {
		return err
	}
	report := evidence.Verify(&doc, keys)
	if report.Failures == nil {
		report.Failures = []evidence.Failure{}
	}
	return writeJSON(w, http.StatusOK, report)
}
