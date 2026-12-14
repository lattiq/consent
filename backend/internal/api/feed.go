package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/store"
)

func (s *Server) readFeed(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	limit, err := limitParam(r)
	if err != nil {
		return err
	}
	var cursor int64
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		if cursor, err = strconv.ParseInt(raw, 10, 64); err != nil || cursor < 0 {
			return badRequest("cursor must be a non-negative integer")
		}
	}
	feed, err := s.Engine.Feed(r.Context(), c, cursor, limit)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, feed)
}

func (s *Server) acknowledge(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	var req struct {
		Events []string `json:"events"`
	}
	body, err := decodeBody(r, &req)
	if err != nil {
		return err
	}
	if len(req.Events) == 0 || len(req.Events) > 1000 {
		return badRequest("events must hold 1 to 1000 ids")
	}
	return s.idempotent(w, r, c, body, true, func(*engine.Idem) (int, any, error) {
		acked, rejected, err := s.Engine.Ack(r.Context(), c, req.Events)
		if err != nil {
			return 0, nil, err
		}
		if rejected == nil {
			rejected = []string{}
		}
		return http.StatusOK, map[string]any{"acknowledged": acked, "rejected": rejected}, nil
	})
}

type systemItem struct {
	System         consent.ID   `json:"system"`
	Purposes       []consent.ID `json:"purposes"`
	Cursor         *int64       `json:"cursor"`
	LastReadAt     *time.Time   `json:"last_read_at"`
	Lag            int64        `json:"lag"`
	Unacknowledged struct {
		Total    int64      `json:"total"`
		Overdue  int64      `json:"overdue"`
		OldestAt *time.Time `json:"oldest_at"`
	} `json:"unacknowledged"`
}

func (s *Server) listSystems(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	overdue := time.Hour
	if raw := r.URL.Query().Get("overdue"); raw != "" {
		var err error
		if overdue, err = parseDuration(raw); err != nil {
			return badRequest("overdue: " + err.Error())
		}
	}
	cur := s.Engine.Config.Current()
	if cur == nil {
		return engine.ErrNotReady
	}
	rows, head, err := s.Store.Systems(r.Context(), cur.Bundle.File.SystemIDs(), overdue)
	if err != nil {
		return err
	}
	items := make([]systemItem, len(rows))
	for i, row := range rows {
		it := systemItem{System: row.System, Purposes: s.Engine.Config.MappedPurposes(row.System), Cursor: row.Cursor, Lag: row.Lag,
			LastReadAt: optTime(row.LastReadAt)}
		if it.Purposes == nil {
			it.Purposes = []consent.ID{}
		}
		it.Unacknowledged.Total, it.Unacknowledged.Overdue, it.Unacknowledged.OldestAt = row.Unacked, row.UnackedOverdue, optTime(row.OldestUnacked)
		items[i] = it
	}
	return writeJSON(w, http.StatusOK, map[string]any{"head": head, "items": items})
}

type purposeStats struct {
	ByState                map[consent.State]int64 `json:"by_state"`
	StaleNotice            int64                   `json:"stale_notice"`
	NoticePending          int64                   `json:"notice_pending"`
	ExpiringWithinReminder int64                   `json:"expiring_within_reminder"`
	NeedsReconsent         int64                   `json:"needs_reconsent"`
}

func (s *Server) getStats(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	st, err := s.Store.LatestStats(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, statsBody(st))
}

func statsBody(st *store.Stats) any {
	purposes := make(map[consent.ID]purposeStats, len(st.Purposes))
	for id, p := range st.Purposes {
		purposes[id] = purposeStats{ByState: p.ByState, StaleNotice: p.StaleNotice, NoticePending: p.NoticePending,
			ExpiringWithinReminder: p.ExpiringWithinReminder, NeedsReconsent: p.NeedsReconsent}
	}
	return struct {
		AsOf           time.Time                                       `json:"as_of"`
		ConfigVersion  int                                             `json:"config_version"`
		Purposes       map[consent.ID]purposeStats                     `json:"purposes"`
		Channels30d    map[consent.Channel]map[consent.EventType]int64 `json:"channels_30d"`
		Unacknowledged map[consent.ID]int64                            `json:"unacknowledged"`
	}{st.AsOf, st.ConfigVersion, purposes, st.Channels30d, st.Unacknowledged}
}
