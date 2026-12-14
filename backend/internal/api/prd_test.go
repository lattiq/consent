package api

// One end-to-end scenario per PRD requirement ID (DEF, CAP, STO, USE, MAN, WDR), run against
// the HTTP API on an embedded Postgres 16 with the lending example. TestPRD/<ID> is the test
// docs/traceability.md names for the ID. Time moves by changing the engine clock; config
// changes go through the engine's Publish, the code path behind POST /v1/config/versions.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/auth"
	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/evidence"
	"github.com/lattiq/consent/backend/internal/notice"
	"github.com/lattiq/consent/backend/internal/sign"
)

const (
	offers       = "loan-offers-sms"
	partners     = "partner-cross-sell"
	underwriting = "loan-underwriting"
	servicing    = "account-servicing"
	day          = 24 * time.Hour
)

// prd is a PG-backed env with a movable clock and a config the test edits and republishes.
type prd struct {
	*env
	t       *testing.T
	clock   time.Time
	file    *config.File
	edits   []func(*config.File)
	content *config.Content
}

func newPRD(t *testing.T) *prd {
	t.Helper()
	p := &prd{env: newEnv(t, newPGStore(t)), t: t, clock: time.Now().UTC().Truncate(time.Second)}
	p.eng.Now = func() time.Time { return p.clock }
	var err error
	if p.content, err = config.LoadContent(contentDir); err != nil {
		t.Fatal(err)
	}
	if p.file, err = config.Load(lendingConfig); err != nil {
		t.Fatal(err)
	}
	return p
}

// advance moves the clock and makes sure the checks partitions for the new month exist, as the leader's partition job would.
func (p *prd) advance(d time.Duration) {
	p.clock = p.clock.Add(d)
	for _, m := range []time.Time{p.clock, p.clock.AddDate(0, 1, 0)} {
		if err := p.st.EnsureCheckPartition(context.Background(), time.Date(m.Year(), m.Month(), 1, 0, 0, 0, 0, time.UTC)); err != nil {
			p.t.Fatal(err)
		}
	}
}

// publish applies mutate to the working config and publishes it as the next version.
func (p *prd) publish(mutate func(*config.File)) []config.Finding {
	p.t.Helper()
	// The engine keeps what it is given, so each publish renders a fresh copy with every edit applied again.
	file, err := config.Load(lendingConfig)
	if err != nil {
		p.t.Fatal(err)
	}
	p.edits = append(p.edits, mutate)
	for _, apply := range p.edits {
		apply(file)
	}
	p.file = file
	b, findings, err := config.Render(p.file, "../../examples/lending", p.content)
	if err != nil {
		p.t.Fatal(err)
	}
	if len(findings) > 0 {
		return findings
	}
	_, findings, err = p.eng.Publish(context.Background(), engine.Caller{Subject: "owner"}, p.eng.Config.Current().Number, *b)
	if err != nil {
		p.t.Fatal(err)
	}
	return findings
}

func (p *prd) mustPublish(mutate func(*config.File)) {
	p.t.Helper()
	if findings := p.publish(mutate); len(findings) > 0 {
		p.t.Fatalf("publish: %+v", findings)
	}
}

type purposeEdit struct{ id string }

func (e purposeEdit) purpose(file *config.File) *consent.Purpose {
	for i := range file.Purposes {
		if file.Purposes[i].ID == consent.ID(e.id) {
			return &file.Purposes[i]
		}
	}
	panic("no purpose " + e.id)
}

// edit returns a mutator that changes one purpose and raises its version and the notice version, which pins it.
func edit(id string, change func(*consent.Purpose)) func(*config.File) {
	return func(f *config.File) {
		pu := purposeEdit{id}.purpose(f)
		change(pu)
		pu.Version++
		f.Notices[0].Version++
	}
}

func acc(purpose string) map[string]any {
	return map[string]any{"purpose": purpose, "choice": "accept"}
}
func dec(purpose string) map[string]any {
	return map[string]any{"purpose": purpose, "choice": "decline"}
}

// app captures as the principal from the mobile app against the current English notice.
func (p *prd) app(principal string, choices ...map[string]any) reply {
	p.t.Helper()
	return p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": principal, "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": p.noticeRef("en"), "choices": choices,
	})
}

func (p *prd) mustApp(principal string, choices ...map[string]any) []consent.Event {
	p.t.Helper()
	r := p.app(principal, choices...)
	if r.status != 201 {
		p.t.Fatalf("capture: %d %s", r.status, r.body)
	}
	var out struct {
		Events []consent.Event `json:"events"`
	}
	r.json(p.t, &out)
	return out.Events
}

// guardian captures for a child as a guardian with a verification reference.
func (p *prd) guardian(principal string, choices ...map[string]any) reply {
	p.t.Helper()
	return p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": principal, "child_or_ward": true, "channel": "branch", "method": "screen", "notice": p.noticeRef("en"),
		"actor":   map[string]any{"type": "guardian", "id": "PARENT-1", "verification": map[string]any{"method": "digilocker", "place": "PUN-04", "reference": "DL-8841"}},
		"choices": choices,
	})
}

// operator captures with a staff token as the signed-in operator.
func (p *prd) operator(principal string, extra map[string]any, choices ...map[string]any) reply {
	p.t.Helper()
	body := map[string]any{
		"principal": principal, "actor": map[string]any{"type": "operator", "id": "staff-operator"}, "channel": "branch", "method": "read_aloud",
		"notice": p.noticeRef("hi"), "choices": choices,
	}
	for k, v := range extra {
		body[k] = v
	}
	return p.call("POST", "/v1/captures", p.staff[auth.RoleOperator], body)
}

type answer struct {
	Principal string     `json:"principal"`
	Purpose   string     `json:"purpose"`
	Valid     bool       `json:"valid"`
	Basis     string     `json:"basis"`
	Until     *time.Time `json:"until"`
	Reason    string     `json:"reason"`
}

// check asks as system about each principal x purpose and returns the results in order.
func (p *prd) check(system string, principals, purposes []string) []answer {
	p.t.Helper()
	r := p.call("POST", "/v1/checks", p.key(system, auth.ScopeCheck), map[string]any{"principals": principals, "purposes": purposes})
	var out struct {
		Results []answer `json:"results"`
	}
	r.json(p.t, &out)
	if r.status != 200 || len(out.Results) != len(principals)*len(purposes) {
		p.t.Fatalf("check: %d %s", r.status, r.body)
	}
	return out.Results
}

func (p *prd) one(system, principal, purpose string) answer {
	p.t.Helper()
	return p.check(system, []string{principal}, []string{purpose})[0]
}

func (p *prd) artefact(principal string) engine.Artefact {
	p.t.Helper()
	r := p.call("GET", "/v1/principals/"+principal, p.staff[auth.RoleAuditor], nil)
	var a engine.Artefact
	r.json(p.t, &a)
	if r.status != 200 {
		p.t.Fatalf("artefact: %d %s", r.status, r.body)
	}
	return a
}

func (p *prd) events(principal string) []consent.Event {
	p.t.Helper()
	r := p.call("GET", "/v1/principals/"+principal+"/events?limit=200", p.staff[auth.RoleAuditor], nil)
	var out struct {
		Items []consent.Event `json:"items"`
	}
	r.json(p.t, &out)
	if r.status != 200 {
		p.t.Fatalf("events: %d %s", r.status, r.body)
	}
	return out.Items
}

func (p *prd) sequence() {
	p.t.Helper()
	if _, err := p.st.Sequence(context.Background(), 1000, p.eng.Config.SystemsByPurpose()); err != nil {
		p.t.Fatal(err)
	}
}

type feedItem struct {
	Seq         int64         `json:"seq"`
	AckRequired bool          `json:"ack_required"`
	Event       consent.Event `json:"event"`
}

func (p *prd) feed(system string) []feedItem {
	p.t.Helper()
	p.sequence()
	r := p.call("GET", "/v1/feed?limit=500", p.key(system, auth.ScopeFeed), nil)
	var out struct {
		Items []feedItem `json:"items"`
	}
	r.json(p.t, &out)
	if r.status != 200 {
		p.t.Fatalf("feed: %d %s", r.status, r.body)
	}
	return out.Items
}

func (p *prd) lastEvent(principal string, typ consent.EventType, purpose string) consent.Event {
	p.t.Helper()
	evs := p.events(principal)
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Type == typ && (purpose == "" || string(evs[i].Purpose) == purpose) {
			return evs[i]
		}
	}
	p.t.Fatalf("no %s event for %s in %d events", typ, principal, len(evs))
	return consent.Event{}
}

func (p *prd) mustHaveReason(r reply, status int, code string) {
	p.t.Helper()
	if r.status != status || !strings.Contains(string(r.body), code) {
		p.t.Fatalf("want %d with %q, got %d %s", status, code, r.status, r.body)
	}
}

func eq[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func TestPRD(t *testing.T) {
	cases := []struct {
		id  string
		run func(*testing.T, *prd)
	}{
		{"DEF-1", prdDEF1}, {"DEF-2", prdDEF2}, {"DEF-3", prdDEF3}, {"DEF-4", prdDEF4}, {"DEF-5", prdDEF5},
		{"DEF-6", prdDEF6}, {"DEF-7", prdDEF7}, {"DEF-8", prdDEF8}, {"DEF-9", prdDEF9},
		{"CAP-1", prdCAP1}, {"CAP-2", prdCAP2}, {"CAP-3", prdCAP3}, {"CAP-4", prdCAP4},
		{"CAP-5", prdCAP5}, {"CAP-6", prdCAP6}, {"CAP-7", prdCAP7},
		{"STO-1", prdSTO1}, {"STO-2", prdSTO2}, {"STO-3", prdSTO3}, {"STO-4", prdSTO4},
		{"STO-5", prdSTO5}, {"STO-6", prdSTO6}, {"STO-7", prdSTO7}, {"STO-8", prdSTO8},
		{"USE-1", prdUSE1}, {"USE-2", prdUSE2}, {"USE-3", prdUSE3}, {"USE-4", prdUSE4},
		{"MAN-1", prdMAN1}, {"MAN-2", prdMAN2}, {"MAN-3", prdMAN3}, {"MAN-4", prdMAN4},
		{"MAN-5", prdMAN5}, {"MAN-6", prdMAN6},
		{"WDR-1", prdWDR1}, {"WDR-2", prdWDR2}, {"WDR-3", prdWDR3}, {"WDR-4", prdWDR4},
		{"WDR-5", prdWDR5}, {"WDR-6", prdWDR6},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) { c.run(t, newPRD(t)) })
	}
}

// DEF-1: a purpose has an ID, description, data items, legal basis and validity; a purpose without them is refused.
func prdDEF1(t *testing.T, p *prd) {
	owner := p.staff[auth.RoleComplianceOwner]
	var v struct {
		Config struct {
			Purposes []map[string]any `json:"purposes"`
		} `json:"config"`
	}
	p.call("GET", "/v1/config/versions/current", owner, nil).json(t, &v)
	byID := map[string]map[string]any{}
	for _, pu := range v.Config.Purposes {
		byID[pu["id"].(string)] = pu
	}
	o := byID[offers]
	eq(t, "legal basis", o["legal_basis"], any("consent"))
	eq(t, "validity", o["validity"], any("P365D"))
	eq(t, "data items", fmt.Sprint(o["data_items"]), "[mobile credit_bureau_score]")
	if o["description"].(map[string]any)["en"] == "" {
		t.Error("no description")
	}
	eq(t, "legitimate use", byID[servicing]["legal_basis"], any("legitimate_use"))
	eq(t, "until withdrawn", byID[underwriting]["validity"], nil)

	var cfg map[string]json.RawMessage
	p.call("GET", "/v1/config/versions/1", owner, nil).json(t, &cfg)
	var m map[string]any
	if err := json.Unmarshal(cfg["config"], &m); err != nil {
		t.Fatal(err)
	}
	delete(m["purposes"].([]any)[3].(map[string]any), "description")
	body := map[string]any{"previous_version": 1, "config": m, "notices": decodeAny(t, cfg["notices"]), "messages": decodeAny(t, cfg["messages"])}
	p.mustHaveReason(p.call("POST", "/v1/config/versions", owner, body), 422, "config_invalid")
}

// DEF-2: mandatory and optional purposes are told apart; a mandatory purpose cannot be pre-selected.
func prdDEF2(t *testing.T, p *prd) {
	var n struct {
		Purposes []struct {
			ID        string `json:"id"`
			Mandatory bool   `json:"mandatory"`
		} `json:"purposes"`
	}
	p.call("GET", "/v1/notices/onboarding?lang=en", p.key("mobile-app", auth.ScopeRead), nil).json(t, &n)
	got := map[string]bool{}
	for _, pu := range n.Purposes {
		got[pu.ID] = pu.Mandatory
	}
	eq(t, "underwriting mandatory", got[underwriting], true)
	eq(t, "offers mandatory", got[offers], false)
	eq(t, "partners mandatory", got[partners], false)
}

// DEF-3: a purpose that continues after withdrawal stays valid by law, and the person is shown the reason.
func prdDEF3(t *testing.T, p *prd) {
	p.mustApp("D3-1", acc(underwriting), acc(offers))
	p.mustApp("D3-1", dec(underwriting), dec(offers))
	u := p.one("los", "D3-1", underwriting)
	eq(t, "underwriting valid by law", u.Valid && u.Basis == "law", true)
	o := p.one("sms-campaigns", "D3-1", offers)
	eq(t, "offers valid after withdrawal", o.Valid, false)
	a := p.artefact("D3-1")
	eq(t, "state", a.Purposes[underwriting].State, consent.StateWithdrawn)
	if !strings.Contains(a.Purposes[underwriting].ContinuesAfterWithdrawal, "RBI") {
		t.Errorf("reason not shown: %q", a.Purposes[underwriting].ContinuesAfterWithdrawal)
	}
}

// DEF-4: a purpose barred for children refuses a guardian; tracking, monitoring and advertising are barred by default.
func prdDEF4(t *testing.T, p *prd) {
	p.mustHaveReason(p.guardian("KID-D4", acc(offers)), 409, "child_barred")
	if r := p.guardian("KID-D4", dec(offers)); r.status != 201 {
		t.Fatalf("guardian decline: %d %s", r.status, r.body)
	}
	eq(t, "check", p.one("sms-campaigns", "KID-D4", offers).Reason, "child_barred")

	raw, err := os.ReadFile(lendingConfig)
	if err != nil {
		t.Fatal(err)
	}
	const barred = "    child_barred: true\n    category: targeted_advertising\n    continues_after_withdrawal: null\n    systems: [partner-gateway]"
	if !bytes.Contains(raw, []byte(barred)) {
		t.Fatal("example config changed shape")
	}
	omitted := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(omitted, bytes.Replace(raw, []byte(barred), []byte(strings.TrimPrefix(barred, "    child_barred: true\n")), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := config.Load(omitted)
	if err != nil {
		t.Fatal(err)
	}
	for _, pu := range f.Purposes {
		if pu.ID == partners {
			eq(t, "child_barred defaults on for targeted advertising", pu.ChildBarred, true)
		}
	}
}

// DEF-5: a notice carries text in each language it provides, with the data, purposes and the ways to withdraw, exercise rights and complain.
func prdDEF5(t *testing.T, p *prd) {
	read := p.key("mobile-app", auth.ScopeRead)
	for _, lang := range []string{"en", "hi"} {
		var n struct {
			Language string `json:"language"`
			Text     string `json:"text"`
			Links    struct {
				Withdraw, Rights string
				ComplainToBoard  string `json:"complain_to_board"`
			} `json:"links"`
			Purposes []struct {
				DataItems []string `json:"data_items"`
			} `json:"purposes"`
		}
		r := p.call("GET", "/v1/notices/onboarding?lang="+lang, read, nil)
		r.json(t, &n)
		eq(t, lang+" language", n.Language, lang)
		for _, link := range []string{n.Links.Withdraw, n.Links.Rights, n.Links.ComplainToBoard} {
			if link == "" || !strings.Contains(n.Text, link) {
				t.Errorf("%s notice text lacks link %q", lang, link)
			}
		}
		eq(t, lang+" purposes", len(n.Purposes), 4)
		if len(n.Purposes[0].DataItems) == 0 {
			t.Errorf("%s notice lists no data items", lang)
		}
	}
	eq(t, "a scheduled language without a text", p.call("GET", "/v1/notices/onboarding?lang=ta", read, nil).status, 404)
	eq(t, "a code outside the 23", p.call("GET", "/v1/notices/onboarding?lang=xx", read, nil).status, 400)
	eq(t, "languages the product knows", len(consent.Languages), 23)
}

// DEF-6: only mapped systems may check or receive changes for a purpose.
func prdDEF6(t *testing.T, p *prd) {
	p.mustApp("D6-1", acc(offers))
	eq(t, "mapped system", p.one("sms-campaigns", "D6-1", offers).Valid, true)
	eq(t, "unmapped system", p.one("los", "D6-1", offers).Reason, "not_mapped")
	seesGiven := func(system string) bool {
		for _, it := range p.feed(system) {
			if it.Event.Type == consent.Given && it.Event.Purpose == offers {
				return true
			}
		}
		return false
	}
	eq(t, "feed of the mapped system", seesGiven("sms-campaigns"), true)
	eq(t, "feed of an unmapped system", seesGiven("los"), false)
}

// DEF-7: publishing creates a new version and every past version stays, unchanged.
func prdDEF7(t *testing.T, p *prd) {
	owner := p.staff[auth.RoleComplianceOwner]
	before := p.call("GET", "/v1/config/versions/1", owner, nil)
	oldNotice := p.call("GET", "/v1/notices/onboarding?lang=en&version=5", p.key("mobile-app", auth.ScopeRead), nil)
	p.mustPublish(edit(offers, func(pu *consent.Purpose) { pu.DataItems = []consent.ID{"mobile"}; pu.NeedsReconsent = true }))
	after := p.call("GET", "/v1/config/versions/1", owner, nil)
	eq(t, "version 1 is unchanged", string(after.body), string(before.body))
	type texts struct{ Hash, Text string }
	var was, now texts
	oldNotice.json(t, &was)
	p.call("GET", "/v1/notices/onboarding?lang=en&version=5", p.key("mobile-app", auth.ScopeRead), nil).json(t, &now)
	eq(t, "old notice is unchanged", now, was)
	var cur struct {
		Version int  `json:"version"`
		Current bool `json:"current"`
	}
	p.call("GET", "/v1/notices/onboarding?lang=en", p.key("mobile-app", auth.ScopeRead), nil).json(t, &cur)
	eq(t, "current notice version", cur.Version, 6)
	var list struct {
		Items []struct{ Version int } `json:"items"`
	}
	p.call("GET", "/v1/config/versions", owner, nil).json(t, &list)
	eq(t, "versions kept", len(list.Items), 2)
}

// DEF-8: a version marked for re-consent supersedes existing consents; a wording-only change does not.
func prdDEF8(t *testing.T, p *prd) {
	p.mustApp("D8-1", acc(offers), acc(partners))
	p.mustPublish(edit(offers, func(pu *consent.Purpose) { pu.DataItems = []consent.ID{"mobile"}; pu.NeedsReconsent = true }))
	p.mustPublish(edit(partners, func(pu *consent.Purpose) { pu.Mandatory = true }))
	a := p.artefact("D8-1")
	eq(t, "offers", a.Purposes[offers].State, consent.StateSuperseded)
	eq(t, "partners", a.Purposes[partners].State, consent.Active)

	findings := p.publish(edit(underwriting, func(pu *consent.Purpose) { pu.DataItems = []consent.ID{"pan"}; pu.NeedsReconsent = false }))
	if len(findings) == 0 {
		t.Error("a data change without re-consent was published")
	}
}

// DEF-9: a retired purpose takes no new consent; existing records stay.
func prdDEF9(t *testing.T, p *prd) {
	p.mustApp("D9-1", acc(partners))
	old := p.noticeRef("en")
	p.mustPublish(func(f *config.File) {
		purposeEdit{partners}.purpose(f).Retired = true
		n := &f.Notices[0]
		n.Purposes = slices.DeleteFunc(slices.Clone(n.Purposes), func(id consent.ID) bool { return id == partners })
		n.Version++
	})
	r := p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "D9-2", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": old, "choices": []map[string]any{acc(partners)},
	})
	p.mustHaveReason(r, 409, "purpose_retired")
	p.mustHaveReason(p.app("D9-3", acc(partners)), 422, "notice_purpose_mismatch")
	eq(t, "check", p.one("partner-gateway", "D9-1", partners).Reason, "purpose_retired")
	eq(t, "the record stays", p.lastEvent("D9-1", consent.Given, partners).Choice, consent.Accept)
}

// CAP-1: the person sees the current notice version in the language they chose, and the event records both.
func prdCAP1(t *testing.T, p *prd) {
	var n struct {
		Version  int    `json:"version"`
		Language string `json:"language"`
		Current  bool   `json:"current"`
		Hash     string `json:"hash"`
	}
	p.call("GET", "/v1/notices/onboarding?lang=hi", p.key("mobile-app", auth.ScopeRead), nil).json(t, &n)
	eq(t, "language", n.Language, "hi")
	eq(t, "current", n.Current, true)
	r := p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "C1-1", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": p.noticeRef("hi"), "choices": []map[string]any{acc(offers)},
	})
	eq(t, "capture", r.status, 201)
	ev := p.lastEvent("C1-1", consent.Given, offers)
	eq(t, "event notice version", ev.Notice.Version, n.Version)
	eq(t, "event notice language", string(ev.Notice.Language), "hi")
	eq(t, "event notice hash", string(ev.Notice.Hash), n.Hash)
}

// CAP-2: each purpose is accepted or declined on its own; pre-selection is off by default and the record shows it.
func prdCAP2(t *testing.T, p *prd) {
	evs := p.mustApp("C2-1", acc(offers), dec(partners))
	eq(t, "two events", len(evs), 2)
	eq(t, "offers", evs[0].Type, consent.Given)
	eq(t, "partners", evs[1].Type, consent.Declined)
	pre := acc(offers)
	pre["preselected"] = true
	p.mustHaveReason(p.app("C2-2", pre), 409, "preselection_not_allowed")

	p.mustPublish(func(f *config.File) { f.Policy.PreselectOptional = true })
	kept, changed := acc(offers), dec(partners)
	kept["preselected"], changed["preselected"] = true, false
	evs = p.mustApp("C2-3", kept, changed)
	eq(t, "kept the pre-selection", *evs[0].Preselected, true)
	eq(t, "changed the pre-selection", *evs[1].Preselected, false)
}

// CAP-3: mandatory purposes are shown apart and need explicit acceptance by default.
func prdCAP3(t *testing.T, p *prd) {
	p.mustPublish(func(f *config.File) { f.Policy.PreselectOptional = true })
	pre := acc(underwriting)
	pre["preselected"] = true
	p.mustHaveReason(p.app("C3-1", pre), 409, "preselection_not_allowed")
	optional := acc(offers)
	optional["preselected"] = true
	eq(t, "optional may be pre-selected once policy allows", p.app("C3-1", optional).status, 201)
	var n struct {
		Policy struct {
			ExplicitAcceptMandatory bool `json:"explicit_accept_mandatory"`
		} `json:"policy"`
	}
	p.call("GET", "/v1/notices/onboarding?lang=en", p.key("mobile-app", auth.ScopeRead), nil).json(t, &n)
	eq(t, "policy shown to the screen", n.Policy.ExplicitAcceptMandatory, true)
}

// CAP-4: a guardian consents for a child; the record marks the child and carries the guardian and the verification reference.
func prdCAP4(t *testing.T, p *prd) {
	p.mustPublish(edit(offers, func(pu *consent.Purpose) { pu.ChildBarred = false }))
	if r := p.guardian("KID-C4", acc(offers)); r.status != 201 {
		t.Fatalf("guardian accept: %d %s", r.status, r.body)
	}
	ev := p.lastEvent("KID-C4", consent.Given, offers)
	eq(t, "child flag", *ev.ChildOrWard, true)
	eq(t, "actor", ev.Actor.Type, consent.ActorGuardian)
	eq(t, "guardian id", ev.Actor.ID, "PARENT-1")
	eq(t, "verification method", ev.Actor.Verification.Method, "digilocker")
	eq(t, "verification place", ev.Actor.Verification.Place, "PUN-04")
	eq(t, "verification reference", ev.Actor.Verification.Reference, "DL-8841")
	eq(t, "artefact marks the child", p.artefact("KID-C4").ChildOrWard, true)
	p.mustHaveReason(p.app("KID-C4", acc(offers)), 409, "guardian_required")
}

// CAP-5: an operator sees the person's consents, reads the notice in the person's language and records each choice.
func prdCAP5(t *testing.T, p *prd) {
	p.mustApp("C5-1", acc(offers))
	r := p.call("GET", "/v1/principals/C5-1", p.staff[auth.RoleOperator], nil)
	eq(t, "operator reads the consents", r.status, 200)
	eq(t, "state visible", strings.Contains(string(r.body), `"state":"active"`), true)
	if r := p.operator("C5-1", nil, acc(partners), dec(offers)); r.status != 201 {
		t.Fatalf("operator capture: %d %s", r.status, r.body)
	}
	ev := p.lastEvent("C5-1", consent.Given, partners)
	eq(t, "language of the notice read out", string(ev.Notice.Language), "hi")
	eq(t, "method", ev.Method, consent.MethodReadAloud)
	eq(t, "channel", ev.Channel, consent.Channel("branch"))
	eq(t, "actor", ev.Actor.Type, consent.ActorOperator)
	eq(t, "each choice recorded", p.lastEvent("C5-1", consent.Withdrawn, offers).Choice, consent.Decline)
}

// CAP-6: every channel uses the one capture endpoint, and the channel is a label.
func prdCAP6(t *testing.T, p *prd) {
	channels := append(slices.Clone(consent.DefaultChannels), "kiosk")
	p.mustPublish(func(f *config.File) { f.Channels = append(f.Channels, "kiosk") })
	for i, ch := range channels {
		principal := fmt.Sprintf("C6-%d", i)
		r := p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
			"principal": principal, "actor": map[string]any{"type": "principal"}, "channel": string(ch), "method": "screen",
			"notice": p.noticeRef("en"), "choices": []map[string]any{acc(offers)},
		})
		eq(t, "capture on "+string(ch), r.status, 201)
		eq(t, "channel recorded", p.lastEvent(principal, consent.Given, offers).Channel, ch)
	}
	r := p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "C6-x", "actor": map[string]any{"type": "principal"}, "channel": "pigeon", "method": "screen",
		"notice": p.noticeRef("en"), "choices": []map[string]any{acc(offers)},
	})
	p.mustHaveReason(r, 422, "channel_unknown")
}

// CAP-7: prior consents import with their original date, channel and source, and stay flagged until the s.5(2) notice is recorded.
func prdCAP7(t *testing.T, p *prd) {
	original := p.clock.AddDate(-1, 0, 0).Truncate(time.Second)
	r := p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "C7-1", "actor": map[string]any{"type": "principal"}, "channel": "branch", "method": "import",
		"import":  map[string]any{"source": "legacy-crm", "original_at": original.Format(time.RFC3339)},
		"choices": []map[string]any{acc(offers)},
	})
	eq(t, "import", r.status, 201)
	ev := p.lastEvent("C7-1", consent.Imported, offers)
	eq(t, "source", ev.Import.Source, "legacy-crm")
	eq(t, "original date", ev.Import.OriginalAt.Equal(original), true)
	eq(t, "channel", ev.Channel, consent.Channel("branch"))
	a := p.artefact("C7-1")
	eq(t, "pending notice", a.Purposes[offers].NoticePending, true)
	eq(t, "since the original date", a.Purposes[offers].Since.Equal(original), true)

	pending := func() int {
		var l struct {
			Items []struct{ Principal string } `json:"items"`
		}
		p.call("GET", "/v1/principals?purpose="+offers+"&notice_pending=true", p.staff[auth.RoleComplianceOwner], nil).json(t, &l)
		return len(l.Items)
	}
	eq(t, "flagged until the notice is sent", pending(), 1)
	r = p.call("POST", "/v1/principals/C7-1/notice-sent", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"notice": p.noticeRef("en"), "channel": "sms", "actor": map[string]any{"type": "operator", "id": "OP-1"},
	})
	eq(t, "notice-sent", r.status, 201)
	eq(t, "cleared", pending(), 0)
}

// STO-1: every consent action is an event of its own type.
func prdSTO1(t *testing.T, p *prd) {
	seen := map[consent.EventType]bool{}
	note := func(principal string) {
		for _, ev := range p.events(principal) {
			seen[ev.Type] = true
		}
	}
	p.mustApp("S1-1", acc(offers), acc(underwriting), dec(partners)) // given, given, declined
	p.mustApp("S1-1", acc(offers), acc(underwriting))                // renewed, changed
	p.mustApp("S1-1", dec(offers))                                   // withdrawn
	p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "S1-2", "actor": map[string]any{"type": "principal"}, "channel": "branch", "method": "import",
		"import": map[string]any{"source": "legacy", "original_at": p.clock.AddDate(-1, 0, 0).Format(time.RFC3339)}, "choices": []map[string]any{acc(offers)},
	})
	p.mustApp("S1-3", acc(offers), acc(partners))
	p.advance(366 * day)
	p.runExpiry()
	p.mustPublish(edit(underwriting, func(pu *consent.Purpose) { pu.DataItems = []consent.ID{"pan"}; pu.NeedsReconsent = true }))
	p.mustApp("S1-4", acc(underwriting))
	p.mustPublish(edit(underwriting, func(pu *consent.Purpose) {
		pu.DataItems = []consent.ID{"pan", "bank_statement"}
		pu.NeedsReconsent = true
	}))
	p.advance(31 * day)
	p.runSupersede()
	for _, id := range []string{"S1-1", "S1-2", "S1-3", "S1-4"} {
		note(id)
	}
	for _, typ := range []consent.EventType{consent.Given, consent.Declined, consent.Changed, consent.Renewed, consent.Withdrawn, consent.Expired, consent.Superseded, consent.Imported} {
		if !seen[typ] {
			t.Errorf("no %s event was recorded", typ)
		}
	}
}

// runExpiry and runSupersede do what the leader's expire and grace jobs do for every candidate.
func (p *prd) runExpiry() {
	p.t.Helper()
	rows, err := p.st.ExpiredCandidates(context.Background(), p.clock, 1000)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, row := range rows {
		if err := p.eng.Expire(context.Background(), row); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *prd) runSupersede() {
	p.t.Helper()
	ctx := context.Background()
	cur := p.eng.Config.Current()
	for _, pu := range cur.Bundle.File.Purposes {
		for v := 1; v <= pu.Version; v++ {
			if at, ok := p.eng.Config.SupersededAt(pu.ID, v); ok {
				if _, err := p.st.StampGrace(ctx, pu.ID, v+1, cur.Bundle.File.Policy.GraceEnds(at), 1000); err != nil {
					p.t.Fatal(err)
				}
			}
		}
	}
	rows, err := p.st.GraceEndedCandidates(ctx, p.clock, 1000)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, row := range rows {
		if err := p.eng.Supersede(ctx, row); err != nil {
			p.t.Fatal(err)
		}
	}
}

// STO-2: an event records UUID, purpose and version, notice version and language, choice, channel, method, time, actor and submitting system.
func prdSTO2(t *testing.T, p *prd) {
	ev := p.mustApp("S2-1", acc(offers))[0]
	eq(t, "uuid length", len(ev.ID), 36)
	eq(t, "purpose", ev.Purpose, consent.ID(offers))
	eq(t, "purpose version", ev.PurposeVersion, 3)
	eq(t, "notice id", ev.Notice.ID, consent.ID("onboarding"))
	eq(t, "notice version", ev.Notice.Version, 5)
	eq(t, "notice language", ev.Notice.Language, consent.English)
	eq(t, "choice", ev.Choice, consent.Accept)
	eq(t, "channel", ev.Channel, consent.Channel("app"))
	eq(t, "method", ev.Method, consent.MethodScreen)
	eq(t, "time", ev.At.Equal(p.clock), true)
	eq(t, "actor", ev.Actor.Type, consent.ActorPrincipal)
	eq(t, "submitting system", ev.System, "mobile-app")
}

// STO-3: a fiduciary adds its own event fields without changing the core, and they are part of the hashed event.
func prdSTO3(t *testing.T, p *prd) {
	r := p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "S3-1", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": p.noticeRef("en"), "choices": []map[string]any{acc(offers)}, "custom": map[string]any{"branch_code": "PUN-04", "campaign": map[string]any{"id": 7}},
	})
	eq(t, "capture", r.status, 201)
	eq(t, "custom stored", fmt.Sprint(p.lastEvent("S3-1", consent.Given, offers).Custom), "map[branch_code:PUN-04 campaign:map[id:7]]")
	doc := p.call("GET", "/v1/principals/S3-1/evidence", p.staff[auth.RoleAuditor], nil)
	eq(t, "export verifies", p.verifyOffline(doc.body).OK, true)
	tampered := bytes.Replace(doc.body, []byte("PUN-04"), []byte("PUN-05"), 1)
	eq(t, "a changed custom field fails verification", p.verifyOffline(tampered).OK, false)
	p.mustHaveReason(p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "S3-2", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": p.noticeRef("en"), "choices": []map[string]any{acc(offers)}, "custom": map[string]any{"ratio": 1.5},
	}), 422, "custom_value_type")
}

// verifyOffline checks an export against the published keys, as a holder of the file would.
func (p *prd) verifyOffline(body []byte) evidence.Report {
	p.t.Helper()
	var keys sign.Set
	p.call("GET", "/v1/jwks", "", nil).json(p.t, &keys)
	var doc evidence.Document
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return evidence.Report{}
	}
	return evidence.Verify(&doc, &keys)
}

// STO-4: events are append-only: the API has no way to change or remove one, and tampering is detected.
func prdSTO4(t *testing.T, p *prd) {
	p.mustApp("S4-1", acc(offers))
	ev := p.events("S4-1")[0]
	owner := p.staff[auth.RoleAdministrator]
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		for _, path := range []string{"/v1/principals/S4-1/events", "/v1/principals/S4-1/events/" + ev.ID, "/v1/captures", "/v1/principals/S4-1"} {
			if r := p.call(m, path, owner, map[string]any{}); r.status < 400 {
				t.Errorf("%s %s answered %d", m, path, r.status)
			}
		}
	}
	eq(t, "event still there", len(p.events("S4-1")) > 0, true)
	doc := p.call("GET", "/v1/principals/S4-1/evidence", p.staff[auth.RoleAuditor], nil)
	eq(t, "clean export", p.verifyOffline(doc.body).OK, true)
	eq(t, "altered event", p.verifyOffline(bytes.Replace(doc.body, []byte(`"accept"`), []byte(`"decline"`), 1)).OK, false)
	var generic map[string]any
	if err := json.Unmarshal(doc.body, &generic); err != nil {
		t.Fatal(err)
	}
	events := generic["events"].([]any)
	generic["events"] = events[1:]
	removed, _ := json.Marshal(generic)
	eq(t, "removed event", p.verifyOffline(removed).OK, false)
}

// STO-5: checks and config changes are recorded as events too.
func prdSTO5(t *testing.T, p *prd) {
	p.mustApp("S5-1", acc(offers))
	p.one("sms-campaigns", "S5-1", offers)
	var logged struct {
		Items []struct {
			Purpose string `json:"purpose"`
			System  string `json:"system"`
			Valid   bool   `json:"valid"`
		} `json:"items"`
	}
	p.call("GET", "/v1/principals/S5-1/checks", p.staff[auth.RoleAuditor], nil).json(t, &logged)
	eq(t, "check logged", len(logged.Items), 1)
	eq(t, "check system", logged.Items[0].System, "sms-campaigns")

	p.mustPublish(func(f *config.File) { f.Policy.ReaskAfterDeclineDays = 60 })
	published := 0
	for _, it := range p.feed("sms-campaigns") {
		if it.Event.Type == consent.ConfigPublished {
			published++
		}
	}
	eq(t, "config_published events on the feed", published, 2)

	day := p.clock
	p.advance(2 * 24 * time.Hour)
	if err := p.eng.Digest(context.Background(), day); err != nil {
		t.Fatal(err)
	}
	fid, err := p.st.AllEvents(context.Background(), consent.FiduciaryChain)
	if err != nil {
		t.Fatal(err)
	}
	var digest *consent.Event
	for i := range fid {
		if fid[i].Type == consent.ChecksDigest {
			digest = &fid[i]
		}
	}
	if digest == nil || *digest.Count != 1 || digest.Day != day.UTC().Format(time.DateOnly) {
		t.Fatalf("checks_digest: %+v", digest)
	}
}

// STO-6: every operator action records the operator's identity from the token.
func prdSTO6(t *testing.T, p *prd) {
	if r := p.operator("S6-1", nil, acc(offers)); r.status != 201 {
		t.Fatalf("operator capture: %d %s", r.status, r.body)
	}
	ev := p.lastEvent("S6-1", consent.Given, offers)
	eq(t, "recorded by", ev.RecordedBy.Subject, "staff-operator")
	eq(t, "actor id", ev.Actor.ID, "staff-operator")
	p.mustHaveReason(p.operator("S6-2", map[string]any{"recorded_by": map[string]any{"subject": "someone-else"}}, acc(offers)), 422, "recorded_by_mismatch")
	p.mustHaveReason(p.call("POST", "/v1/captures", p.staff[auth.RoleOperator], map[string]any{
		"principal": "S6-3", "actor": map[string]any{"type": "operator", "id": "someone-else"}, "channel": "branch", "method": "screen",
		"notice": p.noticeRef("en"), "choices": []map[string]any{acc(offers)},
	}), 422, "recorded_by_mismatch")
}

// STO-7: the event holds the fingerprint of the exact notice text shown, and a different text is refused.
func prdSTO7(t *testing.T, p *prd) {
	var n struct {
		Text string `json:"text"`
		Hash string `json:"hash"`
	}
	p.call("GET", "/v1/notices/onboarding?lang=en", p.key("mobile-app", auth.ScopeRead), nil).json(t, &n)
	ev := p.mustApp("S7-1", acc(offers))[0]
	eq(t, "hash on the event", string(ev.Notice.Hash), n.Hash)
	norm, err := notice.Normalise(n.Text)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "hash matches the text", string(notice.HashText(norm)), n.Hash)
	bad := p.noticeRef("en")
	bad["hash"] = "sha256:" + strings.Repeat("0", 64)
	p.mustHaveReason(p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), map[string]any{
		"principal": "S7-2", "actor": map[string]any{"type": "principal"}, "channel": "app", "method": "screen",
		"notice": bad, "choices": []map[string]any{acc(offers)},
	}), 422, "notice_hash_mismatch")
	doc := p.call("GET", "/v1/principals/S7-1/evidence", p.staff[auth.RoleAuditor], nil)
	eq(t, "export carries the text shown", strings.Contains(string(doc.body), "How Acme Lending Pvt Ltd uses your personal data"), true)
}

// STO-8: the compliance owner exports a person's signed history and anyone can verify it offline.
func prdSTO8(t *testing.T, p *prd) {
	p.mustApp("S8-1", acc(offers), acc(partners))
	p.mustApp("S8-1", dec(offers))
	r := p.call("GET", "/v1/principals/S8-1/evidence", p.staff[auth.RoleComplianceOwner], nil)
	eq(t, "export", r.status, 200)
	var doc evidence.Document
	r.json(t, &doc)
	eq(t, "signed", doc.Signature != "", true)
	rep := p.verifyOffline(r.body)
	eq(t, "verifies offline", rep.OK, true)
	eq(t, "history length", len(doc.Events) >= 3, true)
	eq(t, "no role, no export", p.call("GET", "/v1/principals/S8-1/evidence", p.staff[auth.RoleOperator], nil).status, 403)
}

// USE-1: a system checks several principals against several purposes in one call.
func prdUSE1(t *testing.T, p *prd) {
	p.mustApp("U1-1", acc(offers), acc(partners))
	p.mustApp("U1-2", acc(offers), dec(partners))
	got := p.check("sms-campaigns", []string{"U1-1", "U1-2", "U1-3"}, []string{offers, servicing})
	want := []bool{true, true, true, true, false, true}
	for i, a := range got {
		eq(t, fmt.Sprintf("result %d (%s %s)", i, a.Principal, a.Purpose), a.Valid, want[i])
	}
	eq(t, "order", got[2].Principal+"/"+got[2].Purpose, "U1-2/"+offers)
	r := p.call("POST", "/v1/checks", p.key("sms-campaigns", auth.ScopeCheck), map[string]any{"principals": []string{"U1-1"}, "purposes": []string{"ghost"}})
	eq(t, "unknown purpose", r.status, 400)
}

// USE-2: a not-valid answer carries one of the eight reasons.
func prdUSE2(t *testing.T, p *prd) {
	reasons := map[string]bool{}
	note := func(a answer) {
		if !a.Valid {
			reasons[a.Reason] = true
		}
	}
	p.mustApp("U2-declined", dec(offers))
	p.mustApp("U2-withdrawn", acc(offers))
	p.mustApp("U2-withdrawn", dec(offers))
	p.guardian("U2-kid", dec(partners))
	p.mustApp("U2-expires", acc(offers))
	p.mustApp("U2-superseded", acc(partners))
	for _, a := range []answer{
		p.one("sms-campaigns", "U2-nobody", offers), p.one("sms-campaigns", "U2-declined", offers),
		p.one("sms-campaigns", "U2-withdrawn", offers), p.one("sms-campaigns", "U2-kid", offers), p.one("los", "U2-withdrawn", offers),
	} {
		note(a)
	}
	p.mustPublish(edit(partners, func(pu *consent.Purpose) { pu.DataItems = []consent.ID{"mobile", "pan"}; pu.NeedsReconsent = true }))
	p.advance(31 * day)
	note(p.one("partner-gateway", "U2-superseded", partners))
	p.advance(335 * day)
	note(p.one("sms-campaigns", "U2-expires", offers))
	p.mustPublish(func(f *config.File) {
		purposeEdit{offers}.purpose(f).Retired = true
		n := &f.Notices[0]
		n.Purposes = slices.DeleteFunc(slices.Clone(n.Purposes), func(id consent.ID) bool { return id == offers })
		n.Version++
	})
	note(p.one("sms-campaigns", "U2-expires", offers))
	for _, r := range []string{"never_asked", "declined", "withdrawn", "expired", "superseded", "child_barred", "purpose_retired", "not_mapped"} {
		if !reasons[r] {
			t.Errorf("reason %q never returned; got %v", r, reasons)
		}
	}
}

// USE-3: legitimate-use purposes are always valid; child-barred purposes are never valid for a child.
func prdUSE3(t *testing.T, p *prd) {
	p.guardian("U3-kid", dec(offers))
	p.mustApp("U3-declined", dec(offers))
	for _, who := range []string{"U3-nobody", "U3-kid", "U3-declined"} {
		a := p.one("sms-campaigns", who, servicing)
		eq(t, who+" servicing", a.Valid && a.Basis == "legitimate_use", true)
	}
	for _, purpose := range []string{offers, partners, underwriting} {
		system := map[string]string{offers: "sms-campaigns", partners: "partner-gateway", underwriting: "los"}[purpose]
		a := p.one(system, "U3-kid", purpose)
		eq(t, purpose+" for a child", !a.Valid && a.Reason == "child_barred", true)
	}
	p.mustHaveReason(p.app("U3-x", acc(servicing)), 422, "purpose_not_consent")
}

// USE-4: a system may check only mapped purposes, and the policy switch turns that off.
func prdUSE4(t *testing.T, p *prd) {
	p.mustApp("U4-1", acc(offers))
	eq(t, "unmapped refused", p.one("partner-gateway", "U4-1", offers).Reason, "not_mapped")
	p.mustPublish(func(f *config.File) { f.Policy.MappedSystemsOnly = false })
	eq(t, "policy off, unmapped system sees the consent", p.one("partner-gateway", "U4-1", offers).Valid, true)
}

// MAN-1: the person sees each consent by state with the notice version agreed and the date.
func prdMAN1(t *testing.T, p *prd) {
	p.mustApp("M1-1", acc(offers), dec(partners))
	a := p.artefact("M1-1")
	o := a.Purposes[offers]
	eq(t, "state", o.State, consent.Active)
	eq(t, "notice version", o.Notice.Version, 5)
	eq(t, "date", o.Since != nil && o.Since.Equal(p.clock), true)
	eq(t, "expiry shown", o.Expires != nil, true)
	eq(t, "declined shown", a.Purposes[partners].State, consent.StateDeclined)
	eq(t, "legitimate use shown", a.Purposes[servicing].Valid, true)
}

// MAN-2: changing one purpose leaves the others alone.
func prdMAN2(t *testing.T, p *prd) {
	p.mustApp("M2-1", acc(offers), acc(partners), acc(underwriting))
	before := p.artefact("M2-1")
	p.mustApp("M2-1", dec(partners))
	after := p.artefact("M2-1")
	eq(t, "partners", after.Purposes[partners].State, consent.StateWithdrawn)
	for _, id := range []consent.ID{offers, underwriting} {
		eq(t, string(id)+" state", after.Purposes[id].State, before.Purposes[id].State)
		eq(t, string(id)+" since", after.Purposes[id].Since.Equal(*before.Purposes[id].Since), true)
	}
}

// MAN-3: a version that needs re-consent supersedes consents, which stay valid through the grace period; the person is asked again.
func prdMAN3(t *testing.T, p *prd) {
	p.mustApp("M3-1", acc(offers))
	p.mustPublish(edit(offers, func(pu *consent.Purpose) { pu.DataItems = []consent.ID{"mobile"}; pu.NeedsReconsent = true }))
	published := p.eng.Config.Current().PublishedAt
	a := p.one("sms-campaigns", "M3-1", offers)
	eq(t, "valid in grace", a.Valid, true)
	eq(t, "valid until grace ends", a.Until != nil && a.Until.Equal(published.AddDate(0, 0, 30)), true)
	eq(t, "state", p.artefact("M3-1").Purposes[offers].State, consent.StateSuperseded)

	p.runSupersede()
	rows, _ := p.st.ReminderCandidates(context.Background(), p.clock, 100)
	for _, row := range rows {
		if err := p.eng.Remind(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	msg := p.lastEvent("M3-1", consent.Message, offers)
	eq(t, "the person is asked again", msg.Template, consent.TemplateReconsentNeeded)

	p.advance(31 * day)
	eq(t, "invalid after grace", p.one("sms-campaigns", "M3-1", offers).Reason, "superseded")
	p.runSupersede()
	eq(t, "superseded event", p.lastEvent("M3-1", consent.Superseded, offers).PurposeVersion, 3)
	p.mustApp("M3-1", acc(offers))
	again := p.one("sms-campaigns", "M3-1", offers)
	eq(t, "valid again at the new version", again.Valid, true)
	eq(t, "pinned version", p.lastEvent("M3-1", consent.Given, offers).PurposeVersion, 4)
}

// MAN-4: duration consents expire; a reminder goes out before expiry; the person can renew.
func prdMAN4(t *testing.T, p *prd) {
	p.mustApp("M4-1", acc(offers))
	p.advance(340 * day)
	rows, _ := p.st.ReminderCandidates(context.Background(), p.clock.AddDate(0, 0, 30), 100)
	eq(t, "reminder candidates", len(rows), 1)
	if err := p.eng.Remind(context.Background(), rows[0]); err != nil {
		t.Fatal(err)
	}
	msg := p.lastEvent("M4-1", consent.Message, offers)
	eq(t, "reminder template", msg.Template, consent.TemplateExpiryReminder)
	eq(t, "to the message system", msg.ToSystem, consent.ID("notifier"))

	p.mustApp("M4-1", acc(offers))
	eq(t, "renewed", p.lastEvent("M4-1", consent.Renewed, offers).Choice, consent.Accept)
	p.advance(30 * day)
	eq(t, "valid after the old expiry", p.one("sms-campaigns", "M4-1", offers).Valid, true)
	p.mustApp("M4-2", acc(offers))
	p.advance(366 * day)
	eq(t, "expired", p.one("sms-campaigns", "M4-2", offers).Reason, "expired")
	p.runExpiry()
	eq(t, "expired event", p.lastEvent("M4-2", consent.Expired, offers).Purpose, consent.ID(offers))
}

// MAN-5: the compliance owner sees who still needs re-consent under an old version.
func prdMAN5(t *testing.T, p *prd) {
	p.mustApp("M5-1", acc(offers))
	p.mustApp("M5-2", acc(offers))
	p.mustPublish(edit(offers, func(pu *consent.Purpose) { pu.DataItems = []consent.ID{"mobile"}; pu.NeedsReconsent = true }))
	p.mustApp("M5-2", acc(offers))
	p.runSupersede() // the grace job stamps the rows the listing reads
	var l struct {
		Items []struct {
			Principal      string     `json:"principal"`
			State          string     `json:"state"`
			PurposeVersion int        `json:"purpose_version"`
			GraceEnds      *time.Time `json:"grace_ends"`
		} `json:"items"`
	}
	r := p.call("GET", "/v1/principals?purpose="+offers+"&state=superseded", p.staff[auth.RoleComplianceOwner], nil)
	r.json(t, &l)
	if r.status != 200 || len(l.Items) != 1 || l.Items[0].Principal != "M5-1" || l.Items[0].PurposeVersion != 3 || l.Items[0].GraceEnds == nil {
		t.Fatalf("who needs re-consent: %d %s", r.status, r.body)
	}
	eq(t, "operators cannot list", p.call("GET", "/v1/principals?purpose="+offers, p.staff[auth.RoleOperator], nil).status, 403)
	cur := p.eng.Config.Current().Bundle.File
	if _, err := p.st.ComputeStats(context.Background(), p.clock, cur.Purposes, cur.SystemIDs(), cur.Policy, p.eng.Config); err != nil {
		t.Fatal(err)
	}
	var s struct {
		Purposes map[string]struct {
			ByState map[string]int `json:"by_state"`
		} `json:"purposes"`
	}
	p.call("GET", "/v1/stats", p.staff[auth.RoleComplianceOwner], nil).json(t, &s)
	eq(t, "superseded in stats", s.Purposes[offers].ByState["superseded"], 1)
}

// MAN-6: an operator records a change on the person's behalf.
func prdMAN6(t *testing.T, p *prd) {
	p.mustApp("M6-1", acc(offers), acc(partners))
	if r := p.operator("M6-1", nil, dec(partners)); r.status != 201 {
		t.Fatalf("operator change: %d %s", r.status, r.body)
	}
	ev := p.lastEvent("M6-1", consent.Withdrawn, partners)
	eq(t, "actor", ev.Actor.Type, consent.ActorOperator)
	eq(t, "recorded by", ev.RecordedBy.Subject, "staff-operator")
	eq(t, "offers untouched", p.one("sms-campaigns", "M6-1", offers).Valid, true)
}

// WDR-1: withdrawing one purpose leaves the others.
func prdWDR1(t *testing.T, p *prd) {
	p.mustApp("W1-1", acc(offers), acc(partners))
	evs := p.mustApp("W1-1", dec(offers))
	eq(t, "event", evs[0].Type, consent.Withdrawn)
	eq(t, "offers", p.one("sms-campaigns", "W1-1", offers).Reason, "withdrawn")
	eq(t, "partners", p.one("partner-gateway", "W1-1", partners).Valid, true)
}

// WDR-2: withdrawing is one request on the same endpoint and channel as consenting, and asks for less.
func prdWDR2(t *testing.T, p *prd) {
	give := map[string]any{
		"principal": "W2-1", "actor": map[string]any{"type": "principal"}, "channel": "whatsapp", "method": "screen",
		"notice": p.noticeRef("en"), "choices": []map[string]any{acc(offers)},
	}
	eq(t, "give", p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), give).status, 201)
	withdraw := map[string]any{
		"principal": "W2-1", "actor": map[string]any{"type": "principal"}, "channel": "whatsapp", "method": "screen",
		"choices": []map[string]any{dec(offers)},
	}
	eq(t, "withdraw without a notice", p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), withdraw).status, 201)
	eq(t, "same channel", p.lastEvent("W2-1", consent.Withdrawn, offers).Channel, consent.Channel("whatsapp"))
	delete(give, "notice")
	give["principal"] = "W2-2"
	p.mustHaveReason(p.call("POST", "/v1/captures", p.key("mobile-app", auth.ScopeCapture), give), 422, "notice_required")
}

// WDR-3: a purpose that continues by law keeps running after withdrawal and the person is told why.
func prdWDR3(t *testing.T, p *prd) {
	p.mustApp("W3-1", acc(underwriting))
	p.mustApp("W3-1", dec(underwriting))
	a := p.one("los", "W3-1", underwriting)
	eq(t, "still valid", a.Valid && a.Basis == "law", true)
	entry := p.artefact("W3-1").Purposes[underwriting]
	eq(t, "withdrawal recorded", entry.State, consent.StateWithdrawn)
	eq(t, "reason shown", strings.Contains(entry.ContinuesAfterWithdrawal, "RBI directions"), true)
}

// WDR-4: a guardian withdraws for a child.
func prdWDR4(t *testing.T, p *prd) {
	p.mustPublish(edit(offers, func(pu *consent.Purpose) { pu.ChildBarred = false }))
	if r := p.guardian("KID-W4", acc(offers)); r.status != 201 {
		t.Fatalf("guardian accept: %d %s", r.status, r.body)
	}
	eq(t, "valid", p.one("sms-campaigns", "KID-W4", offers).Valid, true)
	if r := p.guardian("KID-W4", dec(offers)); r.status != 201 {
		t.Fatalf("guardian withdraw: %d %s", r.status, r.body)
	}
	ev := p.lastEvent("KID-W4", consent.Withdrawn, offers)
	eq(t, "by the guardian", ev.Actor.Type, consent.ActorGuardian)
	eq(t, "withdrawn", p.one("sms-campaigns", "KID-W4", offers).Reason, "withdrawn")
}

// WDR-5: an operator records a withdrawal on the person's behalf.
func prdWDR5(t *testing.T, p *prd) {
	p.mustApp("W5-1", acc(offers))
	if r := p.operator("W5-1", nil, dec(offers)); r.status != 201 {
		t.Fatalf("operator withdrawal: %d %s", r.status, r.body)
	}
	ev := p.lastEvent("W5-1", consent.Withdrawn, offers)
	eq(t, "recorded by", ev.RecordedBy.Subject, "staff-operator")
	eq(t, "withdrawn", p.one("sms-campaigns", "W5-1", offers).Reason, "withdrawn")
}

// WDR-6: downstream systems learn of every withdrawal and acknowledge the stop; the compliance owner sees who has not.
func prdWDR6(t *testing.T, p *prd) {
	p.mustApp("W6-1", acc(offers))
	p.mustApp("W6-1", dec(offers))
	var stop *feedItem
	items := p.feed("sms-campaigns")
	for i := range items {
		if items[i].AckRequired {
			stop = &items[i]
		}
	}
	if stop == nil || stop.Event.Type != consent.Withdrawn {
		t.Fatalf("no withdrawal on the feed: %+v", items)
	}
	for _, it := range p.feed("partner-gateway") {
		eq(t, "unmapped system gets no stop", it.AckRequired, false)
	}
	unacked := func() int {
		var s struct {
			Items []struct {
				System         string              `json:"system"`
				Unacknowledged struct{ Total int } `json:"unacknowledged"`
			} `json:"items"`
		}
		p.call("GET", "/v1/systems", p.staff[auth.RoleComplianceOwner], nil).json(t, &s)
		for _, it := range s.Items {
			if it.System == "sms-campaigns" {
				return it.Unacknowledged.Total
			}
		}
		t.Fatal("sms-campaigns not listed")
		return 0
	}
	eq(t, "unacknowledged before", unacked(), 1)
	r := p.call("POST", "/v1/feed/acks", p.key("sms-campaigns", auth.ScopeFeed), map[string]any{"events": []string{stop.Event.ID}})
	eq(t, "ack", r.status, 200)
	eq(t, "unacknowledged after", unacked(), 0)
}
