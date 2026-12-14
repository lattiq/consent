package engine

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// NoticeSentReq is the request of POST /principals/{principal}/notice-sent. [CAP-7]
type NoticeSentReq struct {
	Principal  string
	Notice     consent.NoticeRef
	Channel    consent.Channel
	Actor      consent.Actor
	RecordedBy *consent.RecordedBy // same rules as Capture.RecordedBy [design section 13]
	Idem       *Idem
}

// noticeSentResponse is the stored and served body. [POST /principals/{principal}/notice-sent]
type noticeSentResponse struct {
	Event   consent.Event `json:"event"`
	Cleared []consent.ID  `json:"cleared"`
}

// NoticeSent appends a notice_sent event (with recorded_by under the section 13 rules) and clears
// notice_pending on covered imported consents, committing the finished idempotency row with the event. [CAP-7, design section 22.12]
func (e *Engine) NoticeSent(ctx context.Context, c Caller, req NoticeSentReq) (*consent.Event, []consent.ID, error) {
	if !consent.ValidPrincipal(req.Principal) {
		return nil, nil, invalidAt("/principal", InvalidPrincipal, "principal %q", req.Principal)
	}
	cur, err := e.current()
	if err != nil {
		return nil, nil, err
	}
	if !cur.Bundle.File.Policy.AllowsPrincipal(req.Principal) {
		return nil, nil, invalidAt("/principal", InvalidPrincipal, "principal %q does not match policy.principal_id_pattern", req.Principal)
	}
	if err := checkActor(req.Actor); err != nil {
		return nil, nil, err
	}
	if !cur.Bundle.File.ChannelSet()[req.Channel] {
		return nil, nil, invalid(InvalidChannelUnknown, "channel %q", req.Channel)
	}
	recorded, err := recordedBy(c, req.Actor, req.RecordedBy)
	if err != nil {
		return nil, nil, err
	}
	n, err := e.resolveNotice(req.Notice)
	if err != nil {
		return nil, nil, err
	}
	var event consent.Event
	var cleared []consent.ID
	err = e.Store.Append(ctx, req.Principal, func(p *consent.Principal, rows []consent.Consent) (*store.WriteSet, error) {
		now := e.now()
		ch := newChain(p)
		ev, err := ch.add(consent.Event{
			ID:            newID(now),
			Type:          consent.NoticeSent,
			At:            now,
			ConfigVersion: cur.Number,
			System:        c.system(),
			Notice:        &req.Notice,
			Channel:       req.Channel,
			Actor:         &req.Actor,
			RecordedBy:    recorded,
		})
		if err != nil {
			return nil, err
		}
		cleared = []consent.ID{}
		var upserts []consent.Consent
		for _, row := range rows {
			if row.NoticePending && n.Covers(row.Purpose) {
				row.NoticePending = false
				upserts = append(upserts, row)
				cleared = append(cleared, row.Purpose)
			}
		}
		ch.principal.Lang = req.Notice.Language
		event = ev
		body, err := json.Marshal(noticeSentResponse{Event: ev, Cleared: cleared})
		if err != nil {
			return nil, err
		}
		return &store.WriteSet{Events: ch.events, Upserts: upserts, Principal: ch.principal, Idempotency: req.Idem.finish(http.StatusCreated, body)}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return &event, cleared, nil
}
