package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/sign"
	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/memstore"
)

func newMemEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, memstore.New())
}

func TestCaptureCheckWithdraw(t *testing.T) {
	e := newMemEnv(t)
	check := e.key("sms-campaigns", auth.ScopeCheck)
	checkBody := map[string]any{"principals": []string{"CUST-1", "CUST-2"}, "purposes": []string{"loan-offers-sms"}}

	r := e.call("POST", "/v1/checks", check, checkBody)
	var got struct {
		Results []struct {
			Principal string `json:"principal"`
			Valid     bool   `json:"valid"`
			Reason    string `json:"reason"`
		} `json:"results"`
	}
	r.json(t, &got)
	if r.status != 200 || len(got.Results) != 2 || got.Results[0].Valid || got.Results[0].Reason != "never_asked" {
		t.Fatalf("before capture: %d %s", r.status, r.body)
	}

	r = e.capture("CUST-1", "loan-offers-sms", "accept")
	if r.status != 201 {
		t.Fatalf("capture: %d %s", r.status, r.body)
	}
	var captured struct {
		Events   []consent.Event `json:"events"`
		Artefact struct {
			Signature string `json:"signature"`
		} `json:"artefact"`
	}
	r.json(t, &captured)
	if len(captured.Events) != 1 || captured.Events[0].Type != consent.Given || captured.Artefact.Signature == "" {
		t.Fatalf("capture body: %s", r.body)
	}

	e.call("POST", "/v1/checks", check, checkBody).json(t, &got)
	if !got.Results[0].Valid || got.Results[1].Valid {
		t.Errorf("after accept: %+v", got.Results)
	}
	if r = e.capture("CUST-1", "loan-offers-sms", "decline"); r.status != 201 {
		t.Fatalf("withdraw: %d %s", r.status, r.body)
	}
	e.call("POST", "/v1/checks", check, checkBody).json(t, &got)
	if got.Results[0].Valid || got.Results[0].Reason != "withdrawn" {
		t.Errorf("after withdraw: %+v", got.Results[0])
	}
}

func TestProblems(t *testing.T) {
	e := newMemEnv(t)
	capKey := e.key("mobile-app", auth.ScopeCapture)
	chkKey := e.key("sms-campaigns", auth.ScopeCheck)
	base := func() map[string]any {
		return map[string]any{
			"principal": "CUST-9", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
			"notice": e.noticeRef("en"), "choices": []map[string]any{{"purpose": "loan-offers-sms", "choice": "accept"}},
		}
	}
	with := func(k string, v any) map[string]any { m := base(); m[k] = v; return m }
	badHash := base()
	badHash["notice"].(map[string]any)["hash"] = "sha256:" + strings.Repeat("0", 64)

	e.capture("CUST-5", "partner-cross-sell", "decline")
	reask := base()
	reask["principal"] = "CUST-5"
	reask["actor"] = map[string]any{"type": "operator", "id": "OP-1"}
	reask["choices"] = []map[string]any{{"purpose": "partner-cross-sell", "choice": "accept"}}

	tests := []struct {
		name         string
		path, token  string
		body         any
		status       int
		slug         string
		firstErrCode string
	}{
		{"unknown purpose in capture", "/v1/captures", capKey, with("choices", []map[string]any{{"purpose": "nope", "choice": "accept"}}), 422, "purpose_unknown", ""},
		{"unknown channel", "/v1/captures", capKey, with("channel", "carrier-pigeon"), 422, "channel_unknown", ""},
		{"notice hash mismatch", "/v1/captures", capKey, badHash, 422, "notice_hash_mismatch", ""},
		{"capture refused", "/v1/captures", capKey, reask, 409, "capture_refused", "reask_too_soon"},
		{"unknown purpose in check", "/v1/checks", chkKey, map[string]any{"principals": []string{"A"}, "purposes": []string{"nope"}}, 400, "purpose_unknown", ""},
		{"bad principal in check", "/v1/checks", chkKey, map[string]any{"principals": []string{"a b"}, "purposes": []string{"loan-offers-sms"}}, 422, "principal_invalid", ""},
		{"no choices", "/v1/captures", capKey, with("choices", []any{}), 400, "bad_request", ""},
		{"unknown member", "/v1/captures", capKey, with("choise", 1), 400, "bad_request", ""},
		{"not json", "/v1/captures", capKey, "{", 400, "bad_request", ""},
		{"trailing data", "/v1/checks", chkKey, `{"principals":["A"],"purposes":["loan-offers-sms"]} {}`, 400, "bad_request", ""},
		{"empty principals", "/v1/checks", chkKey, map[string]any{"principals": []string{}, "purposes": []string{"loan-offers-sms"}}, 400, "bad_request", ""},
		{"custom float", "/v1/captures", capKey, with("custom", map[string]any{"x": 1.5}), 422, "custom_value_type", ""},
		{"too large", "/v1/captures", capKey, with("custom", map[string]any{"x": strings.Repeat("a", int(MaxBody))}), 413, "payload_too_large", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := e.call("POST", tc.path, tc.token, tc.body)
			if r.status != tc.status {
				t.Fatalf("status %d, want %d: %s", r.status, tc.status, r.body)
			}
			p := r.problem(t)
			if p.Type != problemPrefix+tc.slug {
				t.Errorf("type %q, want slug %s", p.Type, tc.slug)
			}
			if tc.firstErrCode != "" {
				first, _ := p.Errors[0].(map[string]any)
				if first["code"] != tc.firstErrCode || first["purpose"] != "partner-cross-sell" || first["reask_after"] == nil {
					t.Errorf("errors %v, want a %s refusal for partner-cross-sell", p.Errors, tc.firstErrCode)
				}
			}
		})
	}

	if r := e.call("GET", "/v1/nothing", capKey, nil); r.status != 404 || r.problem(t).Type != problemPrefix+"not_found" {
		t.Errorf("unmatched route: %d %s", r.status, r.body)
	}
}

func TestAuthMatrix(t *testing.T) {
	e := newMemEnv(t)
	capture := e.key("mobile-app", auth.ScopeCapture)
	check := e.key("sms-campaigns", auth.ScopeCheck)
	feed := e.key("sms-campaigns", auth.ScopeFeed)
	read := e.key("mobile-app", auth.ScopeRead)
	staff := e.staff
	admin, owner, op, aud := staff[auth.RoleAdministrator], staff[auth.RoleComplianceOwner], staff[auth.RoleOperator], staff[auth.RoleAuditor]

	// Each route lists the credentials that must be admitted; every other credential must be refused with 403.
	// The operator row follows design section 13: capture, artefacts and notices only.
	all := map[string]string{"capture": capture, "check": check, "feed": feed, "read": read, "admin": admin, "owner": owner, "operator": op, "auditor": aud}
	routes := []struct {
		method, path string
		allowed      []string
	}{
		{"POST", "/v1/captures", []string{"capture", "admin", "operator"}},
		{"POST", "/v1/checks", []string{"check"}},
		{"GET", "/v1/principals?purpose=loan-offers-sms", []string{"admin", "owner", "auditor"}},
		{"GET", "/v1/principals/CUST-1", []string{"read", "admin", "owner", "operator", "auditor"}},
		{"GET", "/v1/principals/CUST-1/events", []string{"read", "admin", "owner", "auditor"}},
		{"GET", "/v1/principals/CUST-1/checks", []string{"admin", "owner", "auditor"}},
		{"POST", "/v1/principals/CUST-1/notice-sent", []string{"capture", "admin", "owner", "operator"}},
		{"GET", "/v1/principals/CUST-1/evidence", []string{"admin", "owner", "auditor"}},
		{"POST", "/v1/evidence/verify", []string{"admin", "owner", "auditor"}},
		{"GET", "/v1/feed", []string{"feed"}},
		{"POST", "/v1/feed/acks", []string{"feed"}},
		{"GET", "/v1/config/versions", []string{"admin", "owner", "auditor"}},
		{"POST", "/v1/config/versions", []string{"admin", "owner"}},
		{"GET", "/v1/config/versions/current", []string{"read", "admin", "owner", "auditor"}},
		{"GET", "/v1/notices/onboarding?lang=en", []string{"read", "capture", "admin", "owner", "operator", "auditor"}},
		{"GET", "/v1/stats", []string{"admin", "owner", "auditor"}},
		{"GET", "/v1/systems", []string{"admin", "owner", "auditor"}},
	}
	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			if r := e.call(rt.method, rt.path, "", "{}"); r.status != 401 || r.header.Get("WWW-Authenticate") == "" {
				t.Errorf("no credential: %d", r.status)
			}
			if r := e.call(rt.method, rt.path, "ck_0000000000000000_"+strings.Repeat("0", 64), "{}"); r.status != 401 {
				t.Errorf("unknown key: %d", r.status)
			}
			for name, token := range all {
				r := e.call(rt.method, rt.path, token, "{}")
				admitted := r.status != 401 && r.status != 403
				want := false
				for _, a := range rt.allowed {
					want = want || a == name
				}
				if admitted != want {
					t.Errorf("%s: status %d, admitted=%v want %v", name, r.status, admitted, want)
				}
				if r.status == 403 && r.problem(t).Type != problemPrefix+"forbidden" {
					t.Errorf("%s: 403 is not a forbidden problem", name)
				}
			}
		})
	}
}

func TestIdempotency(t *testing.T) {
	e := newMemEnv(t)
	first := e.capture("CUST-7", "loan-offers-sms", "accept", "Idempotency-Key", "k1")
	if first.status != 201 || first.header.Get("Idempotent-Replay") != "" {
		t.Fatalf("first: %d %s", first.status, first.body)
	}
	replay := e.capture("CUST-7", "loan-offers-sms", "accept", "Idempotency-Key", "k1")
	if replay.status != 201 || replay.header.Get("Idempotent-Replay") != "true" || !bytes.Equal(replay.body, first.body) {
		t.Fatalf("replay: %d %s", replay.status, replay.body)
	}
	events, _ := e.st.Events(context.Background(), "CUST-7", 0, 100)
	given := 0
	for _, ev := range events {
		if ev.Type == consent.Given {
			given++
		}
	}
	if given != 1 {
		t.Errorf("the replay wrote again: %d given events", given)
	}

	mismatch := e.capture("CUST-7", "partner-cross-sell", "accept", "Idempotency-Key", "k1")
	if mismatch.status != 422 || mismatch.problem(t).Type != problemPrefix+"idempotency_mismatch" {
		t.Errorf("different body: %d %s", mismatch.status, mismatch.body)
	}

	// A key another request still holds is 409 in_progress at once.
	if _, err := e.st.Begin(context.Background(), "system:mobile-app", "busy", []byte("other")); err != nil {
		t.Fatal(err)
	}
	busy := e.capture("CUST-8", "loan-offers-sms", "accept", "Idempotency-Key", "busy")
	if busy.status != 409 || busy.problem(t).Type != problemPrefix+"in_progress" {
		t.Errorf("in flight: %d %s", busy.status, busy.body)
	}

	// A refused capture releases its key, so the corrected request can use it.
	bad := e.capture("CUST-9", "nope", "accept", "Idempotency-Key", "k2")
	good := e.capture("CUST-9", "loan-offers-sms", "accept", "Idempotency-Key", "k2")
	if bad.status != 422 || good.status != 201 {
		t.Errorf("retry after refusal: %d then %d", bad.status, good.status)
	}

	// Keys are per caller.
	other := e.call("POST", "/v1/captures", e.key("los", auth.ScopeCapture), map[string]any{
		"principal": "CUST-7", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": e.noticeRef("en"), "choices": []map[string]any{{"purpose": "loan-offers-sms", "choice": "decline"}},
	}, "Idempotency-Key", "k1")
	if other.status != 201 || other.header.Get("Idempotent-Replay") != "" {
		t.Errorf("same key, other system: %d %s", other.status, other.body)
	}
	if r := e.capture("CUST-7", "loan-offers-sms", "accept", "Idempotency-Key", strings.Repeat("k", 129)); r.status != 400 {
		t.Errorf("long key: %d", r.status)
	}
}

func TestStaffRecordedBy(t *testing.T) {
	e := newMemEnv(t)
	body := func(actorID string, recordedBy any) map[string]any {
		m := map[string]any{
			"principal": "CUST-3", "actor": map[string]any{"type": "operator", "id": actorID}, "channel": "branch", "method": "read_aloud",
			"notice": e.noticeRef("en"), "choices": []map[string]any{{"purpose": "loan-offers-sms", "choice": "accept"}},
		}
		if recordedBy != nil {
			m["recorded_by"] = recordedBy
		}
		return m
	}
	op := e.staff[auth.RoleOperator]
	if r := e.call("POST", "/v1/captures", op, body("someone-else", nil)); r.status != 422 || r.problem(t).Type != problemPrefix+"recorded_by_mismatch" {
		t.Errorf("operator id is not the subject: %d %s", r.status, r.body)
	}
	if r := e.call("POST", "/v1/captures", op, body("staff-operator", map[string]any{"subject": "x"})); r.status != 422 {
		t.Errorf("supplied recorded_by differs: %d %s", r.status, r.body)
	}
	r := e.call("POST", "/v1/captures", op, body("staff-operator", nil))
	var out struct {
		Events []consent.Event `json:"events"`
	}
	r.json(t, &out)
	if r.status != 201 || out.Events[0].RecordedBy == nil || out.Events[0].RecordedBy.Subject != "staff-operator" || out.Events[0].System != consent.JobSystem {
		t.Errorf("staff capture: %d %s", r.status, r.body)
	}
	// A system key supplies recorded_by itself.
	r = e.call("POST", "/v1/captures", e.key("mobile-app", auth.ScopeCapture), body("OP-9", map[string]any{"subject": "teller-4"}))
	r.json(t, &out)
	if r.status != 201 || out.Events[0].RecordedBy.Subject != "teller-4" || out.Events[0].System != "mobile-app" {
		t.Errorf("system capture: %d %s", r.status, r.body)
	}
}

func TestPagination(t *testing.T) {
	e := newMemEnv(t)
	for _, p := range []string{"P-1", "P-2", "P-3"} {
		if r := e.capture(p, "loan-offers-sms", "accept"); r.status != 201 {
			t.Fatal(string(r.body))
		}
	}
	for _, c := range []string{"accept", "decline", "accept", "decline"} {
		e.capture("P-1", "partner-cross-sell", c, "X-Pad", "1")
	}
	owner := e.staff[auth.RoleComplianceOwner]

	var seen []int64
	cursor := ""
	for pages := 0; ; pages++ {
		var p struct {
			Items      []consent.Event `json:"items"`
			NextCursor *string         `json:"next_cursor"`
		}
		r := e.call("GET", "/v1/principals/P-1/events?limit=2&cursor="+cursor, owner, nil)
		r.json(t, &p)
		if r.status != 200 || pages > 5 {
			t.Fatalf("events page %d: %d %s", pages, r.status, r.body)
		}
		for _, ev := range p.Items {
			seen = append(seen, ev.N)
		}
		if p.NextCursor == nil {
			break
		}
		cursor = *p.NextCursor
	}
	if len(seen) < 5 {
		t.Fatalf("events seen %v", seen)
	}
	for i := range seen {
		if seen[i] != int64(i+1) {
			t.Fatalf("events out of order or repeated: %v", seen)
		}
	}
	if r := e.call("GET", "/v1/principals/P-1/events?limit=0", owner, nil); r.status != 400 {
		t.Errorf("limit 0: %d", r.status)
	}
	if r := e.call("GET", "/v1/principals/P-1/events?cursor=abc", owner, nil); r.status != 400 {
		t.Errorf("bad cursor: %d", r.status)
	}

	var list struct {
		AsOf  time.Time `json:"as_of"`
		Items []struct {
			Principal string `json:"principal"`
			State     string `json:"state"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	r := e.call("GET", "/v1/principals?purpose=loan-offers-sms&state=active&limit=2", owner, nil)
	r.json(t, &list)
	if r.status != 200 || len(list.Items) != 2 || list.NextCursor == nil || list.AsOf.IsZero() || list.Items[0].State != "active" {
		t.Fatalf("principals page 1: %d %s", r.status, r.body)
	}
	r = e.call("GET", "/v1/principals?purpose=loan-offers-sms&state=active&limit=2&cursor="+*list.NextCursor, owner, nil)
	r.json(t, &list)
	if len(list.Items) != 1 || list.NextCursor != nil {
		t.Errorf("principals page 2: %s", r.body)
	}
	for q, want := range map[string]int{
		"purpose=loan-offers-sms&state=never_asked":                      400,
		"purpose=loan-offers-sms&state=bogus":                            400,
		"purpose=nope":                                                   400,
		"state=active":                                                   400,
		"purpose=loan-offers-sms&notice_pending=x":                       400,
		"purpose=loan-offers-sms&notice_pending=true&stale_notice=false": 200,
	} {
		if r := e.call("GET", "/v1/principals?"+q, owner, nil); r.status != want {
			t.Errorf("%s: %d, want %d", q, r.status, want)
		}
	}

	e.call("POST", "/v1/checks", e.key("sms-campaigns", auth.ScopeCheck), map[string]any{"principals": []string{"P-1", "P-2", "P-3"}, "purposes": []string{"loan-offers-sms"}})
	var checks struct {
		Items []struct {
			System  string `json:"system"`
			Purpose string `json:"purpose"`
			Valid   bool   `json:"valid"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	r = e.call("GET", "/v1/principals/P-1/checks?limit=1", owner, nil)
	r.json(t, &checks)
	if r.status != 200 || len(checks.Items) != 1 || checks.Items[0].System != "sms-campaigns" || !checks.Items[0].Valid {
		t.Fatalf("checks: %d %s", r.status, r.body)
	}
	for q, want := range map[string]int{"cursor=junk": 400, "from=yesterday": 400, "from=2020-01-01T00:00:00Z&to=2100-01-01T00:00:00Z": 200} {
		if r := e.call("GET", "/v1/principals/P-1/checks?"+q, owner, nil); r.status != want {
			t.Errorf("checks %s: %d, want %d", q, r.status, want)
		}
	}
}

func TestFeedAckSystemsStats(t *testing.T) {
	e := newMemEnv(t)
	ctx := context.Background()
	feedKey := e.key("sms-campaigns", auth.ScopeFeed)
	if r := e.capture("F-1", "loan-offers-sms", "accept"); r.status != 201 {
		t.Fatal(string(r.body))
	}
	if r := e.capture("F-1", "loan-offers-sms", "decline"); r.status != 201 {
		t.Fatal(string(r.body))
	}
	if _, err := e.st.Sequence(ctx, 100, e.eng.Config.SystemsByPurpose()); err != nil {
		t.Fatal(err)
	}

	var feed struct {
		Items []struct {
			Seq         int64         `json:"seq"`
			AckRequired bool          `json:"ack_required"`
			Event       consent.Event `json:"event"`
		} `json:"items"`
		NextCursor int64 `json:"next_cursor"`
		Head       int64 `json:"head"`
	}
	r := e.call("GET", "/v1/feed", feedKey, nil)
	r.json(t, &feed)
	var stop string
	for _, it := range feed.Items {
		if it.AckRequired {
			stop = it.Event.ID
			if it.Event.Type != consent.Withdrawn {
				t.Errorf("ack required on %s", it.Event.Type)
			}
		}
	}
	if r.status != 200 || stop == "" || feed.NextCursor != feed.Head || feed.Head == 0 {
		t.Fatalf("feed: %d %s", r.status, r.body)
	}
	if r := e.call("GET", fmt.Sprintf("/v1/feed?cursor=%d", feed.Head), feedKey, nil); r.status != 200 {
		t.Errorf("feed at head: %d", r.status)
	}
	if r := e.call("GET", "/v1/feed?cursor=-1", feedKey, nil); r.status != 400 {
		t.Errorf("negative cursor: %d", r.status)
	}

	unacked := func() int {
		var s struct {
			Items []struct {
				System         string `json:"system"`
				Unacknowledged struct {
					Total int `json:"total"`
				} `json:"unacknowledged"`
				Cursor *int64 `json:"cursor"`
			} `json:"items"`
		}
		r := e.call("GET", "/v1/systems?overdue=PT2H", e.staff[auth.RoleAuditor], nil)
		r.json(t, &s)
		if r.status != 200 {
			t.Fatalf("systems: %d %s", r.status, r.body)
		}
		for _, it := range s.Items {
			if it.System == "sms-campaigns" {
				if it.Cursor == nil {
					t.Error("sms-campaigns has read the feed but has no cursor")
				}
				return it.Unacknowledged.Total
			}
		}
		t.Fatal("sms-campaigns missing from systems")
		return 0
	}
	if n := unacked(); n != 1 {
		t.Errorf("unacknowledged before ack: %d", n)
	}
	unknown := "019254f0-1a2b-7c3d-8e4f-0a1b2c3d4e5f"
	ack := e.call("POST", "/v1/feed/acks", feedKey, map[string]any{"events": []string{stop, unknown}}, "Idempotency-Key", "ack-1")
	var acked struct {
		Acknowledged int      `json:"acknowledged"`
		Rejected     []string `json:"rejected"`
	}
	ack.json(t, &acked)
	if ack.status != 200 || acked.Acknowledged != 1 || len(acked.Rejected) != 1 || acked.Rejected[0] != unknown {
		t.Fatalf("ack: %d %s", ack.status, ack.body)
	}
	if replay := e.call("POST", "/v1/feed/acks", feedKey, map[string]any{"events": []string{stop, unknown}}, "Idempotency-Key", "ack-1"); replay.header.Get("Idempotent-Replay") != "true" || !bytes.Equal(replay.body, ack.body) {
		t.Errorf("ack replay: %d %s", replay.status, replay.body)
	}
	if n := unacked(); n != 0 {
		t.Errorf("unacknowledged after ack: %d", n)
	}
	if r := e.call("POST", "/v1/feed/acks", feedKey, map[string]any{"events": []string{}}); r.status != 400 {
		t.Errorf("empty ack: %d", r.status)
	}
	if r := e.call("GET", "/v1/systems?overdue=soon", e.staff[auth.RoleAuditor], nil); r.status != 400 {
		t.Errorf("bad overdue: %d", r.status)
	}

	// Staff have no system, so the feed refuses them.
	if r := e.call("GET", "/v1/feed", e.staff[auth.RoleAdministrator], nil); r.status != 401 && r.status != 403 {
		t.Errorf("staff on the feed: %d", r.status)
	}

	auditor := e.staff[auth.RoleAuditor]
	if r := e.call("GET", "/v1/stats", auditor, nil); r.status != 404 {
		t.Errorf("stats before the first snapshot: %d %s", r.status, r.body)
	}
	cur := e.eng.Config.Current().Bundle.File
	if _, err := e.st.ComputeStats(ctx, time.Now(), cur.Purposes, cur.SystemIDs(), cur.Policy, e.eng.Config); err != nil {
		t.Fatal(err)
	}
	var stats struct {
		ConfigVersion int `json:"config_version"`
		Purposes      map[string]struct {
			ByState map[string]int `json:"by_state"`
		} `json:"purposes"`
		Unacknowledged map[string]int `json:"unacknowledged"`
	}
	r = e.call("GET", "/v1/stats", auditor, nil)
	r.json(t, &stats)
	if r.status != 200 || stats.ConfigVersion != 1 || stats.Purposes["loan-offers-sms"].ByState == nil {
		t.Errorf("stats: %d %s", r.status, r.body)
	}
}

func TestConfigEndpoints(t *testing.T) {
	e := newMemEnv(t)
	owner := e.staff[auth.RoleComplianceOwner]

	var list struct {
		Items []struct {
			Version int    `json:"version"`
			Hash    string `json:"hash"`
		} `json:"items"`
	}
	r := e.call("GET", "/v1/config/versions", owner, nil)
	r.json(t, &list)
	if r.status != 200 || len(list.Items) != 1 || list.Items[0].Version != 1 {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	var v1, current map[string]json.RawMessage
	e.call("GET", "/v1/config/versions/1", owner, nil).json(t, &v1)
	e.call("GET", "/v1/config/versions/current", owner, nil).json(t, &current)
	for _, k := range []string{"version", "hash", "published_at", "published_by", "config", "notices", "messages"} {
		if v1[k] == nil || string(v1[k]) != string(current[k]) {
			t.Errorf("member %s: %s vs %s", k, v1[k], current[k])
		}
	}
	for path, want := range map[string]int{"/v1/config/versions/99": 404, "/v1/config/versions/abc": 400, "/v1/config/versions/0": 400} {
		if r := e.call("GET", path, owner, nil); r.status != want {
			t.Errorf("%s: %d, want %d", path, r.status, want)
		}
	}

	publish := func(previous any, mutate func(map[string]any)) reply {
		m := map[string]any{"previous_version": previous, "config": decodeAny(t, v1["config"]), "notices": decodeAny(t, v1["notices"]), "messages": decodeAny(t, v1["messages"])}
		if mutate != nil {
			mutate(m)
		}
		return e.call("POST", "/v1/config/versions", owner, m)
	}
	rename := func(m map[string]any) {
		m["config"].(map[string]any)["fiduciary"].(map[string]any)["name"] = "Acme Lending Limited"
	}
	if r := publish(0, rename); r.status != 409 || r.problem(t).Type != problemPrefix+"version_conflict" {
		t.Errorf("stale previous_version: %d %s", r.status, r.body)
	}
	if r := publish(nil, func(m map[string]any) { delete(m, "previous_version") }); r.status != 400 {
		t.Errorf("missing previous_version: %d %s", r.status, r.body)
	}
	r = publish(1, func(m map[string]any) {
		m["config"].(map[string]any)["purposes"].([]any)[0].(map[string]any)["data_items"] = []any{"mobile"}
	})
	if p := r.problem(t); r.status != 422 || p.Type != problemPrefix+"config_invalid" || len(p.Errors) == 0 {
		t.Errorf("invalid publish: %d %s", r.status, r.body)
	}
	if r := publish(1, func(m map[string]any) { m["config"] = "not an object" }); r.status != 422 {
		t.Errorf("malformed config: %d %s", r.status, r.body)
	}
	var created struct {
		Version int `json:"version"`
	}
	r = publish(1, nil)
	r.json(t, &created)
	if r.status != 200 || created.Version != 1 {
		t.Fatalf("publish of the version in force: %d %s", r.status, r.body)
	}
	if got := e.eng.Config.Current().Number; got != 1 {
		t.Errorf("a no-op publish moved the current version to %d", got)
	}
	r = publish(1, rename)
	r.json(t, &created)
	if r.status != 201 || created.Version != 2 {
		t.Fatalf("publish: %d %s", r.status, r.body)
	}
	if got := e.eng.Config.Current().Number; got != 2 {
		t.Errorf("current version %d", got)
	}
	r = publish(1, rename)
	r.json(t, &created)
	if r.status != 200 || created.Version != 2 || e.eng.Config.Current().Number != 2 {
		t.Fatalf("retry of a publish that succeeded: %d %s", r.status, r.body)
	}
}

func decodeAny(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestNotices(t *testing.T) {
	e := newMemEnv(t)
	read := e.key("mobile-app", auth.ScopeRead)
	var n struct {
		ID        string   `json:"id"`
		Version   int      `json:"version"`
		Languages []string `json:"languages"`
		Hash      string   `json:"hash"`
		Current   bool     `json:"current"`
		Purposes  []struct {
			ID string `json:"id"`
		} `json:"purposes"`
	}
	r := e.call("GET", "/v1/notices/onboarding?lang=hi", read, nil)
	r.json(t, &n)
	if r.status != 200 || n.Version != 5 || !n.Current || n.Hash == "" || len(n.Purposes) != 4 || strings.Join(n.Languages, ",") != "en,hi" {
		t.Fatalf("notice: %d %s", r.status, r.body)
	}
	for path, want := range map[string]int{
		"/v1/notices/onboarding?lang=mr":            404,
		"/v1/notices/missing?lang=en":               404,
		"/v1/notices/onboarding?lang=en&version=4":  404,
		"/v1/notices/onboarding?lang=en&version=5":  200,
		"/v1/notices/onboarding":                    400,
		"/v1/notices/onboarding?lang=xx":            400,
		"/v1/notices/onboarding?lang=en&version=zz": 400,
	} {
		r := e.call("GET", path, read, nil)
		if r.status != want {
			t.Errorf("%s: %d, want %d", path, r.status, want)
		}
		if want >= 400 {
			r.problem(t)
		}
	}
}

func TestArtefactAndEvidence(t *testing.T) {
	e := newMemEnv(t)
	if r := e.capture("E-1", "loan-offers-sms", "accept"); r.status != 201 {
		t.Fatal(string(r.body))
	}
	e.call("POST", "/v1/checks", e.key("sms-campaigns", auth.ScopeCheck), map[string]any{"principals": []string{"E-1"}, "purposes": []string{"loan-offers-sms"}})
	auditor := e.staff[auth.RoleAuditor]

	if r := e.call("GET", "/v1/principals/not%20valid", auditor, nil); r.status != 400 {
		t.Errorf("bad principal: %d", r.status)
	}
	var art struct {
		Chain struct {
			N int `json:"n"`
		} `json:"chain"`
		Purposes map[string]struct {
			State string `json:"state"`
		} `json:"purposes"`
	}
	r := e.call("GET", "/v1/principals/never-seen", auditor, nil)
	r.json(t, &art)
	if r.status != 200 || art.Chain.N != 0 || art.Purposes["loan-offers-sms"].State != "" {
		t.Errorf("principal without events: %d %s", r.status, r.body)
	}

	r = e.call("GET", "/v1/principals/E-1/evidence?checks=true", auditor, nil)
	if r.status != 200 {
		t.Fatalf("export: %d %s", r.status, r.body)
	}
	jwks := e.call("GET", "/v1/jwks", "", nil)
	var keys sign.Set
	jwks.json(t, &keys)
	if jwks.status != 200 || len(keys.Keys) != 1 || keys.Keys[0].Kid != e.signer.KID() {
		t.Fatalf("jwks: %d %s", jwks.status, jwks.body)
	}
	var doc evidence.Document
	dec := json.NewDecoder(bytes.NewReader(r.body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if report := evidence.Verify(&doc, &keys); !report.OK {
		t.Fatalf("offline verification: %+v", report.Failures)
	}
	if len(doc.Checks) != 1 {
		t.Errorf("checks in export: %d", len(doc.Checks))
	}

	var report evidence.Report
	v := e.call("POST", "/v1/evidence/verify", auditor, r.body)
	v.json(t, &report)
	if v.status != 200 || !report.OK || len(report.Checks) != 7 {
		t.Errorf("verify: %d %s", v.status, v.body)
	}
	tampered := bytes.Replace(r.body, []byte(`"accept"`), []byte(`"decline"`), 1)
	v = e.call("POST", "/v1/evidence/verify", auditor, tampered)
	v.json(t, &report)
	if v.status != 200 || report.OK || len(report.Failures) == 0 {
		t.Errorf("tampered export verified: %s", v.body)
	}
	if v = e.call("POST", "/v1/evidence/verify", auditor, "[]"); v.status != 400 {
		t.Errorf("array body: %d", v.status)
	}
}

func TestHealthReadyMetrics(t *testing.T) {
	e := newMemEnv(t)
	if r := e.call("GET", "/healthz", "", nil); r.status != 200 || string(r.body) != "ok" || r.header.Get("X-Consent-Version") != "test" {
		t.Errorf("healthz: %d %q", r.status, r.body)
	}
	if r := e.call("GET", "/readyz", "", nil); r.status != 200 || string(r.body) != "ok" {
		t.Errorf("readyz: %d %q", r.status, r.body)
	}
	if r := e.call("GET", "/metrics", "", nil); r.status != 404 {
		t.Errorf("metrics on the API listener: %d", r.status)
	}
	e.capture("M-1", "loan-offers-sms", "accept")
	e.call("POST", "/v1/checks", e.key("sms-campaigns", auth.ScopeCheck), map[string]any{"principals": []string{"M-1"}, "purposes": []string{"loan-offers-sms"}})
	if err := e.eng.Config.Reload(context.Background(), e.st); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(e.admin.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	text := string(body)
	for _, want := range []string{
		`http_server_request_duration_seconds_count{http_request_method="POST",http_response_status_code="200",http_route="/v1/checks",network_protocol_version="1.1",url_scheme="http"} 1`,
		`http_server_request_duration_seconds_count{http_request_method="POST",http_response_status_code="201",http_route="/v1/captures"`,
		`http_server_request_duration_seconds_bucket{http_request_method="POST",http_response_status_code="200",http_route="/v1/checks",network_protocol_version="1.1",url_scheme="http",le="0.025"}`,
		`http_server_active_requests{http_request_method="POST",url_scheme="http"} 0`,
		`consent_checks_total{consent_check_valid="true"} 1`,
		`consent_events_total{consent_event_type="given"} 1`,
		`consent_config_version 1`,
		`consent_feed_head 0`,
		`consent_feed_lag{consent_system="sms-campaigns"}`,
		`consent_unacked_stops{consent_system="sms-campaigns"} 0`,
		`consent_leader 0`,
		`consent_config_reload_errors_total 0`,
		`go_goroutine_count`,
		`target_info{`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

func TestDrainFlipsReadiness(t *testing.T) {
	e := newMemEnv(t)
	if r := e.call("GET", "/readyz", "", nil); r.status != 200 {
		t.Fatalf("readyz before drain: %d %q", r.status, r.body)
	}
	e.server.Drain()
	if r := e.call("GET", "/readyz", "", nil); r.status != 503 || string(r.body) != "shutting down" {
		t.Errorf("readyz after drain: %d %q", r.status, r.body)
	}
	if r := e.call("GET", "/healthz", "", nil); r.status != 200 {
		t.Errorf("healthz after drain: %d, want 200: the process is still alive", r.status)
	}
}

func TestReadyReasons(t *testing.T) {
	e := newMemEnv(t)
	e.eng.Signer = nil
	if r := e.call("GET", "/readyz", "", nil); r.status != 503 || !strings.Contains(string(r.body), "signing key") {
		t.Errorf("no signer: %d %q", r.status, r.body)
	}
}

func TestLogsCarryNoPrincipal(t *testing.T) {
	e := newMemEnv(t)
	var logs bytes.Buffer
	s := &Server{Engine: e.eng, Store: e.st, Auth: &auth.Authenticator{Keys: e.st}, Log: debugLogger(&logs)}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/checks", strings.NewReader(`{"principals":["SECRET-PERSON-77"],"purposes":["loan-offers-sms"]}`))
	token := e.key("sms-campaigns", auth.ScopeCheck)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	line := logs.String()
	if strings.Contains(line, "SECRET-PERSON-77") {
		t.Errorf("principal id in the log: %s", line)
	}
	if secret := token[strings.LastIndex(token, "_")+1:]; strings.Contains(line, secret) {
		t.Errorf("API key secret in the log: %s", line)
	}
	for _, want := range []string{`"request_id"`, `"consent.system":"sms-campaigns"`, `"http.route":"/v1/checks"`, `"consent.operation":"check"`,
		`"http.request.method":"POST"`, `"http.response.status_code":200`, `"http.server.request.duration"`} {
		if !strings.Contains(line, want) {
			t.Errorf("log line lacks %s: %s", want, line)
		}
	}
}

func TestStorageDownIs503(t *testing.T) {
	e := newMemEnv(t)
	down := &downStore{Store: e.st}
	s := &Server{Engine: e.eng, Store: e.st, Auth: &auth.Authenticator{Keys: e.st}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	engCopy := *e.eng
	engCopy.Store = down
	s.Engine = &engCopy
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/checks", strings.NewReader(`{"principals":["A"],"purposes":["loan-offers-sms"]}`))
	req.Header.Set("Authorization", "Bearer "+e.key("sms-campaigns", auth.ScopeCheck))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "storage_unavailable") {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
}

type downStore struct{ store.Store }

func (downStore) Snapshot(context.Context, []string, []consent.ID) (map[string]*consent.Principal, []consent.Consent, error) {
	return nil, nil, fmt.Errorf("read: %w", context.DeadlineExceeded)
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"PT1H": time.Hour, "PT90M": 90 * time.Minute, "P1DT12H": 36 * time.Hour, "PT30S": 30 * time.Second, "P2D": 48 * time.Hour} {
		if got, err := parseDuration(in); err != nil || got != want {
			t.Errorf("%s: %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "P", "PT", "1H", "PT1X", "P1Y", "-PT1H", "P1DT"} {
		if _, err := parseDuration(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestAdminListenerServesOnlyMetrics(t *testing.T) {
	e := newMemEnv(t)
	resp, err := http.Get(e.admin.URL + "/v1/checks")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("admin listener served the API: %d", resp.StatusCode)
	}
}
