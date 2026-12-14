package api

import (
	"net/http"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
)

const (
	maxChoices    = 50
	maxCustom     = 32
	maxPrincipals = 1000
	maxPurposes   = 50
)

type captureRequest struct {
	Principal   string              `json:"principal"`
	ChildOrWard *bool               `json:"child_or_ward"`
	Actor       consent.Actor       `json:"actor"`
	RecordedBy  *consent.RecordedBy `json:"recorded_by"`
	Channel     consent.Channel     `json:"channel"`
	Method      consent.Method      `json:"method"`
	Notice      *consent.NoticeRef  `json:"notice"`
	Choices     []struct {
		Purpose     consent.ID     `json:"purpose"`
		Choice      consent.Choice `json:"choice"`
		Preselected bool           `json:"preselected"`
	} `json:"choices"`
	Import *consent.Import `json:"import"`
	Custom consent.Custom  `json:"custom"`
}

func (s *Server) capture(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	var req captureRequest
	body, err := decodeBody(r, &req)
	if err != nil {
		return err
	}
	if len(req.Choices) == 0 || len(req.Choices) > maxChoices {
		return badRequest("choices must hold 1 to 50 entries")
	}
	if len(req.Custom) > maxCustom {
		return badRequest("custom holds more than 32 fields")
	}
	in := engine.Capture{
		Principal: req.Principal, ChildOrWard: req.ChildOrWard, Actor: req.Actor, RecordedBy: req.RecordedBy,
		Channel: req.Channel, Method: req.Method, Notice: req.Notice, Import: req.Import, Custom: req.Custom,
	}
	for _, ch := range req.Choices {
		in.Choices = append(in.Choices, engine.ChoiceReq{Purpose: ch.Purpose, Choice: ch.Choice, Preselected: ch.Preselected})
	}
	return s.idempotent(w, r, c, body, false, func(idem *engine.Idem) (int, any, error) {
		in.Idem = idem
		out, err := s.Engine.Capture(r.Context(), c, in)
		if err != nil {
			return 0, nil, err
		}
		for _, ev := range out.Events {
			s.Metrics.event(ev.Type)
		}
		return http.StatusCreated, out, nil
	})
}

type noticeSentRequest struct {
	Notice     consent.NoticeRef   `json:"notice"`
	Channel    consent.Channel     `json:"channel"`
	Actor      consent.Actor       `json:"actor"`
	RecordedBy *consent.RecordedBy `json:"recorded_by"`
}

// noticeSentResponse has the shape the engine stores for a replay.
type noticeSentResponse struct {
	Event   consent.Event `json:"event"`
	Cleared []consent.ID  `json:"cleared"`
}

func (s *Server) markNoticeSent(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	// The engine validates the principal and answers 422 principal_invalid, as the contract
	// says for this route; principalParam would answer 400.
	principal := r.PathValue("principal")
	var req noticeSentRequest
	body, err := decodeBody(r, &req)
	if err != nil {
		return err
	}
	return s.idempotent(w, r, c, body, false, func(idem *engine.Idem) (int, any, error) {
		ev, cleared, err := s.Engine.NoticeSent(r.Context(), c, engine.NoticeSentReq{
			Principal: principal, Notice: req.Notice, Channel: req.Channel, Actor: req.Actor, RecordedBy: req.RecordedBy, Idem: idem,
		})
		if err != nil {
			return 0, nil, err
		}
		s.Metrics.event(ev.Type)
		return http.StatusCreated, noticeSentResponse{Event: *ev, Cleared: cleared}, nil
	})
}

type checkRequest struct {
	Principals []string     `json:"principals"`
	Purposes   []consent.ID `json:"purposes"`
}

type checkResult struct {
	Principal string         `json:"principal"`
	Purpose   consent.ID     `json:"purpose"`
	Valid     bool           `json:"valid"`
	Basis     consent.Basis  `json:"basis,omitempty"`
	Until     *time.Time     `json:"until,omitempty"`
	Reason    consent.Reason `json:"reason,omitempty"`
}

func (s *Server) check(w http.ResponseWriter, r *http.Request, c engine.Caller) error {
	var req checkRequest
	if _, err := decodeBody(r, &req); err != nil {
		return err
	}
	if len(req.Principals) == 0 || len(req.Principals) > maxPrincipals {
		return badRequest("principals must hold 1 to 1000 entries")
	}
	if len(req.Purposes) == 0 || len(req.Purposes) > maxPurposes {
		return badRequest("purposes must hold 1 to 50 entries")
	}
	results, err := s.Engine.Check(r.Context(), c, req.Principals, req.Purposes)
	if err != nil {
		return err
	}
	out := make([]checkResult, len(results))
	for i, res := range results {
		out[i] = checkResult{Principal: res.Principal, Purpose: res.Purpose, Valid: res.Valid, Basis: res.Basis, Until: optTime(res.Until), Reason: res.Reason}
		s.Metrics.check(res.Valid, res.Reason)
	}
	return writeJSON(w, http.StatusOK, map[string]any{"results": out})
}
