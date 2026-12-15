package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/lattiq/consent/backend/internal/auth"
)

// The contract test sends a request for every operation in api/openapi.yaml to a server on
// Postgres and validates each response, success and error, against the schema the spec
// declares for that status. Request bodies are the spec's own examples, with the references
// that depend on the published config (notice hash, event ids) swapped for real ones.

type spec struct {
	t    *testing.T
	doc  map[string]any
	comp *jsonschema.Compiler
	seen map[string]map[int]bool // operationId -> statuses validated
}

func loadSpec(t *testing.T) *spec {
	t.Helper()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	js, err := yaml.YAMLToJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource("openapi.json", doc); err != nil {
		t.Fatal(err)
	}
	return &spec{t: t, doc: doc.(map[string]any), comp: c, seen: map[string]map[int]bool{}}
}

// operations lists operationId -> (path, method).
func (s *spec) operations() map[string][2]string {
	ops := map[string][2]string{}
	for path, item := range s.doc["paths"].(map[string]any) {
		for method, op := range item.(map[string]any) {
			if o, ok := op.(map[string]any); ok && o["operationId"] != nil {
				ops[o["operationId"].(string)] = [2]string{path, method}
			}
		}
	}
	return ops
}

func escape(s string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(s)
}

// resolve follows a local $ref.
func (s *spec) resolve(v any) any {
	for {
		m, ok := v.(map[string]any)
		ref, isRef := m["$ref"].(string)
		if !ok || !isRef {
			return v
		}
		cur := any(s.doc)
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cur = cur.(map[string]any)[strings.NewReplacer("~1", "/", "~0", "~").Replace(part)]
		}
		v = cur
	}
}

func (s *spec) operation(id string) (path, method string, op map[string]any) {
	pm, ok := s.operations()[id]
	if !ok {
		s.t.Fatalf("operation %s is not in the spec", id)
	}
	return pm[0], pm[1], s.doc["paths"].(map[string]any)[pm[0]].(map[string]any)[pm[1]].(map[string]any)
}

// example returns the named request example of an operation, or its only example.
func (s *spec) example(id, name string) any {
	_, _, op := s.operation(id)
	media := s.resolve(op["requestBody"]).(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
	if name != "" {
		return clone(media["examples"].(map[string]any)[name].(map[string]any)["value"])
	}
	if ex, ok := media["example"]; ok {
		return clone(ex)
	}
	t := s.t
	t.Fatalf("%s has no single example", id)
	return nil
}

func clone(v any) any {
	raw, _ := json.Marshal(v)
	out, _ := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	return out
}

// validateRequest checks an example against the operation's request schema.
func (s *spec) validateRequest(id string, body any) {
	s.t.Helper()
	path, method, op := s.operation(id)
	if op["requestBody"] == nil {
		return
	}
	ptr := fmt.Sprintf("openapi.json#/paths/%s/%s/requestBody/content/application~1json/schema", escape(path), method)
	sch, err := s.comp.Compile(ptr)
	if err != nil {
		s.t.Fatalf("%s request schema: %v", id, err)
	}
	if err := sch.Validate(clone(body)); err != nil {
		s.t.Errorf("%s: the example request violates its schema: %v", id, err)
	}
}

// check validates a reply against the response declared for its status and content type.
func (s *spec) check(id string, r reply, wantStatus int) {
	s.t.Helper()
	if r.status != wantStatus {
		s.t.Errorf("%s: status %d, want %d: %s", id, r.status, wantStatus, r.body)
		return
	}
	path, method, op := s.operation(id)
	responses := op["responses"].(map[string]any)
	key := strconv.Itoa(r.status)
	decl, ok := responses[key]
	if !ok {
		key = "default"
		if decl, ok = responses[key]; !ok {
			s.t.Errorf("%s: status %d is neither declared nor covered by default", id, r.status)
			return
		}
	}
	ct, _, _ := strings.Cut(r.header.Get("Content-Type"), ";")
	media, ok := s.resolve(decl).(map[string]any)["content"].(map[string]any)[ct].(map[string]any)
	if !ok {
		s.t.Errorf("%s: %d responds %q, which the spec does not declare", id, r.status, ct)
		return
	}
	if s.seen[id] == nil {
		s.seen[id] = map[int]bool{}
	}
	s.seen[id][r.status] = true
	schemaRef := fmt.Sprintf("openapi.json#/paths/%s/%s/responses/%s/content/%s/schema", escape(path), method, key, escape(ct))
	if ref, isRef := decl.(map[string]any)["$ref"].(string); isRef {
		schemaRef = "openapi.json#" + strings.TrimPrefix(ref, "#") + "/content/" + escape(ct) + "/schema"
	}
	if _, ok := media["schema"]; !ok {
		return
	}
	sch, err := s.comp.Compile(schemaRef)
	if err != nil {
		s.t.Fatalf("%s: compile %s: %v", id, schemaRef, err)
	}
	var v any = string(r.body)
	if strings.Contains(ct, "json") {
		if v, err = jsonschema.UnmarshalJSON(bytes.NewReader(r.body)); err != nil {
			s.t.Errorf("%s: body is not JSON: %v: %s", id, err, r.body)
			return
		}
	}
	if err := sch.Validate(v); err != nil {
		s.t.Errorf("%s %d: response violates the spec: %v\n%s", id, r.status, err, r.body)
	}
}

func setPath(m any, path ...string) func(any) {
	return func(v any) {
		cur := m.(map[string]any)
		for _, p := range path[:len(path)-1] {
			cur = cur[p].(map[string]any)
		}
		cur[path[len(path)-1]] = v
	}
}

func TestContract(t *testing.T) {
	sp := loadSpec(t)
	e := newEnv(t, newPGStore(t))
	ctx := context.Background()

	capture := e.key("mobile-app", auth.ScopeCapture)
	check := e.key("sms-campaigns", auth.ScopeCheck)
	feed := e.key("sms-campaigns", auth.ScopeFeed)
	read := e.key("mobile-app", auth.ScopeRead)
	owner, auditor, operator := e.staff[auth.RoleComplianceOwner], e.staff[auth.RoleAuditor], e.staff[auth.RoleOperator]

	// Every example request must satisfy its own request schema.
	for _, c := range []struct{ id, name string }{{"capture", "branch"}, {"capture", "withdraw"}, {"capture", "guardian"}, {"capture", "import"}, {"check", ""}, {"markNoticeSent", ""}, {"acknowledge", ""}} {
		sp.validateRequest(c.id, sp.example(c.id, c.name))
	}

	// renderNotice: the real hash each capture example needs.
	var notice struct {
		Hash string `json:"hash"`
	}
	r := e.call("GET", "/v1/notices/onboarding?lang=hi", read, nil)
	sp.check("renderNotice", r, 200)
	r.json(t, &notice)
	sp.check("renderNotice", e.call("GET", "/v1/notices/onboarding?lang=en&version=5", capture, nil), 200)
	sp.check("renderNotice", e.call("GET", "/v1/notices/nope?lang=en", read, nil), 404)
	realNotice := func(lang string) map[string]any {
		return e.noticeRef(lang)
	}

	// capture: the branch example is the first event on CUST-0042871.
	branch := sp.example("capture", "branch")
	setPath(branch, "notice")(realNotice("hi"))
	sp.check("capture", e.call("POST", "/v1/captures", capture, branch), 201)
	withdraw := sp.example("capture", "withdraw")
	sp.check("capture", e.call("POST", "/v1/captures", capture, withdraw), 201)
	imp := sp.example("capture", "import")
	sp.check("capture", e.call("POST", "/v1/captures", capture, imp), 201)
	guardian := sp.example("capture", "guardian")
	setPath(guardian, "notice")(realNotice("hi"))
	setPath(guardian, "choices")([]any{map[string]any{"purpose": "loan-underwriting", "choice": "accept", "preselected": false}})
	sp.check("capture", e.call("POST", "/v1/captures", capture, guardian), 409) // a ward cannot be asked for a child-barred purpose
	badNotice := sp.example("capture", "branch")
	setPath(badNotice, "notice")(realNotice("hi"))
	setPath(badNotice, "notice", "hash")("sha256:" + strings.Repeat("a", 64))
	sp.check("capture", e.call("POST", "/v1/captures", capture, badNotice), 422)
	sp.check("capture", e.call("POST", "/v1/captures", capture, "{"), 400)
	busyKey, busyBody := "contract-busy", sp.example("capture", "withdraw")
	if _, err := e.st.Begin(ctx, "system:mobile-app", busyKey, []byte("held elsewhere")); err != nil {
		t.Fatal(err)
	}
	sp.check("capture", e.call("POST", "/v1/captures", capture, busyBody, "Idempotency-Key", busyKey), 409)

	// check
	checkBody := sp.example("check", "")
	sp.check("check", e.call("POST", "/v1/checks", check, checkBody), 200)
	setPath(checkBody, "purposes")([]any{"no-such-purpose"})
	sp.check("check", e.call("POST", "/v1/checks", check, checkBody), 400)

	// principals
	sp.check("getArtefact", e.call("GET", "/v1/principals/CUST-0042871", read, nil), 200)
	sp.check("getArtefact", e.call("GET", "/v1/principals/CUST-0042871", operator, nil), 200)
	sp.check("listEvents", e.call("GET", "/v1/principals/CUST-0042871/events?limit=1", read, nil), 200)
	sp.check("listChecks", e.call("GET", "/v1/principals/CUST-0042871/checks", auditor, nil), 200)
	sp.check("listPrincipals", e.call("GET", "/v1/principals?purpose=loan-offers-sms&state=withdrawn", owner, nil), 200)
	sp.check("listPrincipals", e.call("GET", "/v1/principals?purpose=loan-offers-sms&state=never_asked", owner, nil), 400)

	// notice-sent: CUST-0001234 holds an imported consent.
	sent := sp.example("markNoticeSent", "")
	setPath(sent, "notice")(realNotice("en"))
	sp.check("markNoticeSent", e.call("POST", "/v1/principals/CUST-0001234/notice-sent", capture, sent), 201)
	sp.check("markNoticeSent", e.call("POST", "/v1/principals/CUST-0001234/notice-sent", capture, sent, "Idempotency-Key", busyKey), 409)
	setPath(sent, "notice", "hash")("sha256:" + strings.Repeat("b", 64))
	sp.check("markNoticeSent", e.call("POST", "/v1/principals/CUST-0001234/notice-sent", capture, sent), 422)
	// A malformed path principal is 422 principal_invalid at /principal on this route, not 400.
	bad := e.call("POST", "/v1/principals/bad%20id/notice-sent", capture, sent)
	sp.check("markNoticeSent", bad, 422)
	if b := string(bad.body); !strings.Contains(b, `"principal_invalid"`) || !strings.Contains(b, `"/principal"`) {
		t.Errorf("markNoticeSent with a malformed principal: want principal_invalid at /principal, got %s", b)
	}

	// evidence
	ev := e.call("GET", "/v1/principals/CUST-0042871/evidence?checks=true", owner, nil)
	sp.check("exportEvidence", ev, 200)
	sp.check("verifyEvidence", e.call("POST", "/v1/evidence/verify", auditor, ev.body), 200)
	sp.check("getJWKS", e.call("GET", "/v1/jwks", "", nil), 200)

	// feed: the withdrawal of loan-offers-sms is a stop for sms-campaigns.
	if _, err := e.st.Sequence(ctx, 1000, e.eng.Config.SystemsByPurpose()); err != nil {
		t.Fatal(err)
	}
	fr := e.call("GET", "/v1/feed", feed, nil)
	sp.check("readFeed", fr, 200)
	var page struct {
		Items []struct {
			AckRequired bool `json:"ack_required"`
			Event       struct {
				ID string `json:"id"`
			} `json:"event"`
		} `json:"items"`
	}
	fr.json(t, &page)
	acks := sp.example("acknowledge", "")
	for _, it := range page.Items {
		if it.AckRequired {
			setPath(acks, "events")([]any{it.Event.ID})
		}
	}
	sp.check("acknowledge", e.call("POST", "/v1/feed/acks", feed, acks), 200)
	sp.check("acknowledge", e.call("POST", "/v1/feed/acks", feed, acks, "Idempotency-Key", busyKey), 200)
	sp.check("acknowledge", e.call("POST", "/v1/feed/acks", feed, acks, "Idempotency-Key", busyKey), 200)
	if _, err := e.st.Begin(ctx, "system:sms-campaigns", "ack-busy", []byte("held elsewhere")); err != nil {
		t.Fatal(err)
	}
	sp.check("acknowledge", e.call("POST", "/v1/feed/acks", feed, acks, "Idempotency-Key", "ack-busy"), 409)

	// config
	sp.check("listConfigVersions", e.call("GET", "/v1/config/versions", owner, nil), 200)
	sp.check("getConfigVersion", e.call("GET", "/v1/config/versions/current", read, nil), 200)
	sp.check("getConfigVersion", e.call("GET", "/v1/config/versions/7", read, nil), 404)
	var current map[string]any
	e.call("GET", "/v1/config/versions/1", read, nil).json(t, &current)
	bundle := map[string]any{"previous_version": 1, "config": current["config"], "notices": current["notices"], "messages": current["messages"]}
	sp.check("publishConfig", e.call("POST", "/v1/config/versions", owner, bundle), 200)
	fiduciary := bundle["config"].(map[string]any)["fiduciary"].(map[string]any)
	fiduciary["name"] = "Acme Lending Limited"
	sp.check("publishConfig", e.call("POST", "/v1/config/versions", owner, bundle), 201)
	sp.check("publishConfig", e.call("POST", "/v1/config/versions", owner, bundle), 200)
	fiduciary["name"] = "Acme Lending Plc"
	sp.check("publishConfig", e.call("POST", "/v1/config/versions", owner, bundle), 409)
	bundle["previous_version"] = 2
	bundle["config"].(map[string]any)["purposes"].([]any)[0].(map[string]any)["data_items"] = []any{"mobile"}
	sp.check("publishConfig", e.call("POST", "/v1/config/versions", owner, bundle), 422)

	// compliance
	sp.check("getStats", e.call("GET", "/v1/stats", auditor, nil), 404) // no snapshot before the first run of the stats job
	cur := e.eng.Config.Current().Bundle.File
	if _, err := e.st.ComputeStats(ctx, time.Now(), cur.Purposes, cur.SystemIDs(), cur.Policy, e.eng.Config); err != nil {
		t.Fatal(err)
	}
	sp.check("getStats", e.call("GET", "/v1/stats", auditor, nil), 200)
	sp.check("listSystems", e.call("GET", "/v1/systems?overdue="+url.QueryEscape("PT1H"), owner, nil), 200)

	// ops
	sp.check("health", e.call("GET", "/healthz", "", nil), 200)
	sp.check("ready", e.call("GET", "/readyz", "", nil), 200)
	sp.check("getOpenAPI", e.call("GET", "/openapi.yaml", "", nil), 200)
	resp, err := http.Get(e.admin.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("metrics: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sp.seen["metrics"] = map[int]bool{200: true}

	// Negative cases for every operation group: unauthenticated 401, wrong role 403, a bad limit 400
	// and an oversized body 413. Each reply is validated against the response the spec declares.
	for id, pm := range sp.operations() {
		_, _, op := sp.operation(id)
		if op["security"] != nil && len(op["security"].([]any)) == 0 {
			continue
		}
		path := strings.NewReplacer("{principal}", "CUST-0042871", "{version}", "1", "{notice}", "onboarding").Replace(pm[0])
		if path == "/notices/onboarding" {
			path += "?lang=en"
		}
		if path == "/principals" {
			path += "?purpose=loan-offers-sms"
		}
		wrongRole := e.key("los", auth.ScopeFeed)
		if id == "readFeed" || id == "acknowledge" {
			wrongRole = read
		}
		method := strings.ToUpper(pm[1])
		sp.check(id, e.call(method, "/v1"+path, "", "{}"), 401)
		sp.check(id, e.call(method, "/v1"+path, wrongRole, "{}"), 403)
	}
	for _, c := range []struct{ id, path, token string }{
		{"listPrincipals", "/v1/principals?purpose=loan-offers-sms&limit=0", owner},
		{"listEvents", "/v1/principals/CUST-0042871/events?limit=1001", read},
		{"listChecks", "/v1/principals/CUST-0042871/checks?limit=x", auditor},
		{"readFeed", "/v1/feed?limit=0", feed},
	} {
		sp.check(c.id, e.call("GET", c.path, c.token, nil), 400)
	}
	for _, c := range []struct {
		id, path, token string
		limit           int64
	}{
		{"capture", "/v1/captures", capture, MaxBody},
		{"check", "/v1/checks", check, MaxBody},
		{"markNoticeSent", "/v1/principals/CUST-0042871/notice-sent", capture, MaxBody},
		{"acknowledge", "/v1/feed/acks", feed, MaxBody},
		{"verifyEvidence", "/v1/evidence/verify", auditor, MaxLargeBody},
		{"publishConfig", "/v1/config/versions", owner, MaxLargeBody},
	} {
		sp.check(c.id, e.call("POST", c.path, c.token, strings.Repeat(" ", int(c.limit)+1)), 413)
	}

	// Completeness: every status the server can emit for an operation is declared by name, with
	// default for the rest. Each operation declares what the middleware alone can produce.
	for id, pm := range sp.operations() {
		_, _, op := sp.operation(id)
		declared := op["responses"].(map[string]any)
		want := []string{"default"}
		if op["security"] == nil || len(op["security"].([]any)) > 0 {
			want = append(want, "401", "403")
		}
		if pm[1] == "post" && id != "health" {
			want = append(want, "413")
		}
		if id == "getStats" {
			want = append(want, "404")
		}
		for _, status := range want {
			if _, ok := declared[status]; !ok {
				t.Errorf("operation %s does not declare %s", id, status)
			}
		}
	}

	// Every operation was exercised, with its success status.
	ids := make([]string, 0)
	for id := range sp.operations() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		_, _, op := sp.operation(id)
		ok := false
		for status := range op["responses"].(map[string]any) {
			if n, _ := strconv.Atoi(status); n >= 200 && n < 300 && sp.seen[id][n] {
				ok = true
			}
		}
		if !ok {
			t.Errorf("operation %s: no validated success response (saw %v)", id, sp.seen[id])
		}
	}
}
