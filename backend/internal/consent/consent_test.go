package consent

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"
)

func TestCheckCustom(t *testing.T) {
	t.Parallel()
	big := json.Number("9007199254740992")
	cases := []struct {
		name string
		in   Custom
		ok   bool
	}{
		{"empty", Custom{}, true},
		{"scalars", Custom{"s": "x", "b": true, "n": nil, "i": 5, "i64": int64(-7), "u": uint(3)}, true},
		{"nested", Custom{"o": map[string]any{"a": []any{1, "two", nil, Custom{"z": false}}}}, true},
		{"json number integer", Custom{"n": json.Number("42")}, true},
		{"integral float from encoding/json", Custom{"f": float64(5)}, true},
		{"max integer", Custom{"i": int64(MaxInteger)}, true},
		{"min integer", Custom{"i": int64(-MaxInteger)}, true},
		{"float", Custom{"f": 1.5}, false},
		{"float32", Custom{"f": float32(0.25)}, false},
		{"nan", Custom{"f": math.NaN()}, false},
		{"inf", Custom{"f": math.Inf(1)}, false},
		{"integer above 2^53", Custom{"i": int64(MaxInteger + 1)}, false},
		{"integer below -2^53", Custom{"i": int64(-MaxInteger - 1)}, false},
		{"uint above 2^53", Custom{"i": uint64(1 << 60)}, false},
		{"json number float", Custom{"n": json.Number("1.5")}, false},
		{"json number big", Custom{"n": big}, false},
		{"float in array", Custom{"a": []any{1, 2.5}}, false},
		{"float in nested object", Custom{"o": map[string]any{"x": 0.1}}, false},
		{"unsupported type", Custom{"t": time.Now()}, false},
		{"byte slice", Custom{"b": []byte("x")}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckCustom(c.in)
			if c.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !c.ok && !errors.Is(err, ErrCustomValue) {
				t.Fatalf("want ErrCustomValue, got %v", err)
			}
		})
	}
}

func TestEventFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		prior    State
		duration bool
		choice   Choice
		want     EventType
	}{
		{NeverAsked, false, Accept, Given},
		{NeverAsked, false, Decline, Declined},
		{StateDeclined, false, Accept, Given},
		{StateDeclined, false, Decline, Declined},
		{StateWithdrawn, false, Accept, Given},
		{StateWithdrawn, false, Decline, Declined},
		{Active, true, Accept, Renewed},
		{Active, true, Decline, Withdrawn},
		{Active, false, Accept, Changed},
		{Active, false, Decline, Withdrawn},
		{StateSuperseded, false, Accept, Given},
		{StateSuperseded, true, Accept, Given},
		{StateSuperseded, false, Decline, Declined},
		{StateExpired, true, Accept, Renewed},
		{StateExpired, true, Decline, Declined},
	}
	for _, c := range cases {
		if got := EventFor(c.prior, c.duration, c.choice); got != c.want {
			t.Errorf("EventFor(%s, duration=%v, %s) = %s, want %s", c.prior, c.duration, c.choice, got, c.want)
		}
	}
}

type fakeHistory map[ID]map[int]time.Time

func (h fakeHistory) SupersededAt(p ID, v int) (time.Time, bool) {
	s, ok := h[p][v]
	return s, ok
}

var (
	now      = time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	later    = now.Add(24 * time.Hour)
	earlier  = now.Add(-24 * time.Hour)
	policy   = Policy{ReaskAfterDeclineDays: 90, SupersededGraceDays: 30, ExpiryReminderDays: 30, MappedSystemsOnly: true}
	noHist   = fakeHistory{}
	purposeA = ID("a")
)

func TestDerive(t *testing.T) {
	t.Parallel()
	superAt := now.Add(-48 * time.Hour)
	hist := fakeHistory{purposeA: {1: superAt}}
	cases := []struct {
		name string
		row  *Consent
		h    History
		want Derived
	}{
		{"never asked", nil, noHist, Derived{State: NeverAsked}},
		{"declined keeps stored reask", &Consent{Base: BaseDeclined, ReaskAfter: later}, noHist, Derived{State: StateDeclined, ReaskAfter: later}},
		{"withdrawn", &Consent{Base: BaseWithdrawn}, noHist, Derived{State: StateWithdrawn}},
		{"expired", &Consent{Base: BaseExpired, ExpiresAt: earlier}, noHist, Derived{State: StateExpired, ExpiresAt: earlier}},
		{"superseded keeps stored grace", &Consent{Base: BaseSuperseded, GraceEnds: later}, noHist, Derived{State: StateSuperseded, GraceEnds: later}},
		{"given past expiry", &Consent{Base: BaseGiven, ExpiresAt: earlier, Purpose: purposeA, PurposeVersion: 1}, hist, Derived{State: StateExpired, ExpiresAt: earlier}},
		{"given at expiry instant", &Consent{Base: BaseGiven, ExpiresAt: now}, noHist, Derived{State: StateExpired, ExpiresAt: now}},
		{"given with stamped grace", &Consent{Base: BaseGiven, GraceEnds: later, Purpose: purposeA, PurposeVersion: 1}, hist, Derived{State: StateSuperseded, GraceEnds: later}},
		{"given, expiry wins over stamped grace", &Consent{Base: BaseGiven, ExpiresAt: earlier, GraceEnds: later}, noHist, Derived{State: StateExpired, ExpiresAt: earlier}},
		{"given, unstamped supersession from history", &Consent{Base: BaseGiven, Purpose: purposeA, PurposeVersion: 1}, hist, Derived{State: StateSuperseded, GraceEnds: superAt.AddDate(0, 0, 30)}},
		{"given, later version not superseding", &Consent{Base: BaseGiven, Purpose: purposeA, PurposeVersion: 2}, hist, Derived{State: Active}},
		{"given until withdrawn", &Consent{Base: BaseGiven, Purpose: "b"}, hist, Derived{State: Active}},
		{"given with duration", &Consent{Base: BaseGiven, ExpiresAt: later}, noHist, Derived{State: Active, ExpiresAt: later}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Derive(c.row, policy, c.h, now)
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	consentPurpose := &Purpose{ID: purposeA, LegalBasis: BasisConsent, Systems: []ID{"s1"}}
	continues := &Purpose{ID: purposeA, LegalBasis: BasisConsent, Systems: []ID{"s1"}, ContinuesAfterWithdrawal: Text{"en": "RBI"}}
	retired := &Purpose{ID: purposeA, LegalBasis: BasisConsent, Systems: []ID{"s1"}, Retired: true}
	barred := &Purpose{ID: purposeA, LegalBasis: BasisConsent, Systems: []ID{"s1"}, ChildBarred: true}
	legit := &Purpose{ID: purposeA, LegalBasis: BasisLegitimateUse, Systems: []ID{"s1"}}
	legitBarred := &Purpose{ID: purposeA, LegalBasis: BasisLegitimateUse, Systems: []ID{"s1"}, ChildBarred: true}
	adult := &Principal{ID: "p"}
	child := &Principal{ID: "p", ChildOrWard: true}
	active := &Consent{Principal: "p", Purpose: purposeA, Base: BaseGiven, ExpiresAt: later}
	open := Policy{SupersededGraceDays: 30}

	cases := []struct {
		name   string
		pr     *Principal
		row    *Consent
		p      *Purpose
		system ID
		pol    Policy
		want   Result
	}{
		{"not mapped", adult, active, consentPurpose, "s2", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonNotMapped}},
		{"unmapped system allowed when policy off", adult, active, consentPurpose, "s2", open, Result{Principal: "p", Purpose: purposeA, Valid: true, Basis: ValidByConsent, Until: later}},
		{"retired beats state", adult, active, retired, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonPurposeRetired}},
		{"child barred beats consent", child, active, barred, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonChildBarred}},
		{"child barred beats legitimate use", child, nil, legitBarred, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonChildBarred}},
		{"adult on barred purpose", adult, active, barred, "s1", policy, Result{Principal: "p", Purpose: purposeA, Valid: true, Basis: ValidByConsent, Until: later}},
		{"legitimate use without row", nil, nil, legit, "s1", policy, Result{Purpose: purposeA, Valid: true, Basis: ValidByLegitimateUse}},
		{"never asked", nil, nil, consentPurpose, "s1", policy, Result{Purpose: purposeA, Reason: ReasonNeverAsked}},
		{"active until expiry", adult, active, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Valid: true, Basis: ValidByConsent, Until: later}},
		{"active until withdrawn", adult, &Consent{Principal: "p", Base: BaseGiven}, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Valid: true, Basis: ValidByConsent}},
		{"superseded in grace", adult, &Consent{Base: BaseSuperseded, GraceEnds: later}, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Valid: true, Basis: ValidByConsent, Until: later}},
		{"superseded after grace", adult, &Consent{Base: BaseSuperseded, GraceEnds: earlier}, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonSuperseded}},
		{"superseded at grace instant", adult, &Consent{Base: BaseGiven, GraceEnds: now}, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonSuperseded}},
		{"withdrawn", adult, &Consent{Base: BaseWithdrawn}, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonWithdrawn}},
		{"withdrawn continues by law", adult, &Consent{Base: BaseWithdrawn}, continues, "s1", policy, Result{Principal: "p", Purpose: purposeA, Valid: true, Basis: ValidByLaw}},
		{"declined", adult, &Consent{Base: BaseDeclined}, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonDeclined}},
		{"expired", adult, &Consent{Base: BaseGiven, ExpiresAt: earlier}, consentPurpose, "s1", policy, Result{Principal: "p", Purpose: purposeA, Reason: ReasonExpired}},
		{"principal from row when no principal", nil, &Consent{Principal: "q", Base: BaseDeclined}, consentPurpose, "s1", policy, Result{Principal: "q", Purpose: purposeA, Reason: ReasonDeclined}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Check(c.pr, c.row, c.p, c.system, c.pol, noHist, now)
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestProject(t *testing.T) {
	t.Parallel()
	ref := &NoticeRef{ID: "n", Version: 1, Language: "en", Hash: "sha256:00"}
	stale := true
	year := Validity{Years: 1}
	given := Project(nil, &Event{ID: "e1", Type: Given, At: now, Principal: "p", Purpose: purposeA, PurposeVersion: 2, Choice: Accept, Notice: ref, Channel: "app", StaleNotice: &stale}, year, policy)
	want := Consent{Principal: "p", Purpose: purposeA, Base: BaseGiven, PurposeVersion: 2, EventID: "e1", At: now, Since: now, ExpiresAt: now.AddDate(1, 0, 0), Notice: ref, StaleNotice: true, Channel: "app"}
	if given != want {
		t.Fatalf("given: got %+v, want %+v", given, want)
	}

	t.Run("imported accept starts at original_at and is notice pending", func(t *testing.T) {
		orig := now.AddDate(-2, 0, 0)
		row := Project(nil, &Event{ID: "e", Type: Imported, At: now, Principal: "p", Purpose: purposeA, Choice: Accept, Import: &Import{Source: "crm", OriginalAt: orig}, Channel: "web"}, year, policy)
		if row.Base != BaseGiven || !row.Since.Equal(orig) || !row.ExpiresAt.Equal(orig.AddDate(1, 0, 0)) || !row.NoticePending || row.Notice != nil {
			t.Fatalf("got %+v", row)
		}
	})
	t.Run("imported decline is declined", func(t *testing.T) {
		row := Project(&given, &Event{ID: "e", Type: Imported, At: now, Principal: "p", Purpose: purposeA, Choice: Decline, Import: &Import{Source: "crm", OriginalAt: earlier}}, year, policy)
		if row.Base != BaseDeclined || row.NoticePending || !row.ReaskAfter.Equal(now.AddDate(0, 0, 90)) {
			t.Fatalf("got %+v", row)
		}
	})
	t.Run("decline stores reask_after from policy", func(t *testing.T) {
		row := Project(nil, &Event{ID: "e", Type: Declined, At: now, Principal: "p", Purpose: purposeA, Choice: Decline, Notice: ref}, year, policy)
		if row.Base != BaseDeclined || !row.ReaskAfter.Equal(now.AddDate(0, 0, 90)) || !row.Since.IsZero() || !row.ExpiresAt.IsZero() {
			t.Fatalf("got %+v", row)
		}
	})
	t.Run("decline with wait disabled", func(t *testing.T) {
		row := Project(nil, &Event{ID: "e", Type: Declined, At: now, Choice: Decline}, year, Policy{})
		if !row.ReaskAfter.IsZero() {
			t.Fatalf("got %+v", row)
		}
	})
	t.Run("withdrawal keeps since and notice, drops expiry", func(t *testing.T) {
		row := Project(&given, &Event{ID: "e2", Type: Withdrawn, At: later, Principal: "p", Purpose: purposeA, Choice: Decline, Channel: "app"}, year, policy)
		if row.Base != BaseWithdrawn || !row.Since.Equal(now) || !row.ExpiresAt.IsZero() || row.Notice != ref || row.StaleNotice || row.EventID != "e2" {
			t.Fatalf("got %+v", row)
		}
	})
	t.Run("renewal restarts the clock", func(t *testing.T) {
		row := Project(&given, &Event{ID: "e3", Type: Renewed, At: later, Principal: "p", Purpose: purposeA, Choice: Accept, Notice: ref, Channel: "web"}, year, policy)
		if row.Base != BaseGiven || !row.Since.Equal(later) || !row.ExpiresAt.Equal(later.AddDate(1, 0, 0)) || row.StaleNotice || row.Channel != "web" {
			t.Fatalf("got %+v", row)
		}
	})
	t.Run("expired keeps the consent's facts", func(t *testing.T) {
		row := Project(&given, &Event{ID: "e4", Type: Expired, At: later, Principal: "p", Purpose: purposeA, PurposeVersion: 2}, year, policy)
		if row.Base != BaseExpired || !row.Since.Equal(now) || row.Notice != ref || row.Channel != "app" || row.EventID != "e4" {
			t.Fatalf("got %+v", row)
		}
	})
	t.Run("superseded stores grace_ends from the event", func(t *testing.T) {
		row := Project(&given, &Event{ID: "e5", Type: Superseded, At: later, Principal: "p", Purpose: purposeA, PurposeVersion: 2, GraceEnds: &later}, year, policy)
		if row.Base != BaseSuperseded || !row.GraceEnds.Equal(later) || row.Notice != ref {
			t.Fatalf("got %+v", row)
		}
	})
}

func TestValidity(t *testing.T) {
	t.Parallel()
	cases := map[string]Validity{"": {}, "P1Y": {Years: 1}, "P6M": {Months: 6}, "P365D": {Days: 365}, "P0D": {}}
	for in, want := range cases {
		got, err := ParseValidity(in)
		if err != nil || got != want {
			t.Errorf("ParseValidity(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"P1W", "1Y", "P", "P12345D", "PT1H", "p1y"} {
		if _, err := ParseValidity(bad); err == nil {
			t.Errorf("ParseValidity(%q) accepted", bad)
		}
	}
	if (Validity{Days: 365}).String() != "P365D" || (Validity{}).String() != "" {
		t.Fatal("String")
	}
	if !(Validity{}).End(now).IsZero() || !(Validity{Months: 2}).End(now).Equal(now.AddDate(0, 2, 0)) {
		t.Fatal("End")
	}
	b, err := json.Marshal(struct {
		A Validity `json:"a"`
		B Validity `json:"b"`
	}{Validity{Days: 30}, Validity{}})
	if err != nil || string(b) != `{"a":"P30D","b":null}` {
		t.Fatalf("marshal: %s %v", b, err)
	}
	var back struct{ A, B Validity }
	if err := json.Unmarshal([]byte(`{"A":"P2Y","B":null}`), &back); err != nil || back.A != (Validity{Years: 2}) || !back.B.IsZero() {
		t.Fatalf("unmarshal: %+v %v", back, err)
	}
}

func TestIdentifiers(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"CUST-0042871", "a", "user@example.com", "x:y.z_1"} {
		if !ValidPrincipal(ok) {
			t.Errorf("ValidPrincipal(%q) false", ok)
		}
	}
	for _, bad := range []string{"", "has space", "sl/ash", string(make([]byte, 129))} {
		if ValidPrincipal(bad) {
			t.Errorf("ValidPrincipal(%q) true", bad)
		}
	}
	for _, ok := range []string{"loan-offers-sms", "a", "x_1"} {
		if !ValidID(ok) {
			t.Errorf("ValidID(%q) false", ok)
		}
	}
	for _, bad := range []string{"", "Upper", "-lead", "_lead", "dot.ted"} {
		if ValidID(bad) {
			t.Errorf("ValidID(%q) true", bad)
		}
	}
	if !ValidHash("sha256:"+string(make([]byte, 0))+"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef") || ValidHash("sha256:ABC") {
		t.Fatal("ValidHash")
	}
	if !ValidLanguage("sat") || ValidLanguage("fr") {
		t.Fatal("ValidLanguage")
	}
	if (Text{"en": "e", "hi": "h"}).In("hi") != "h" || (Text{"en": "e"}).In("hi") != "e" {
		t.Fatal("Text.In")
	}
}

func TestTemplateFor(t *testing.T) {
	t.Parallel()
	want := map[EventType]string{Given: TemplateConsentGiven, Imported: TemplateConsentGiven, Declined: TemplateConsentDeclined,
		Changed: TemplateConsentChanged, Renewed: TemplateConsentRenewed, Withdrawn: TemplateWithdrawalEffective}
	for et, tpl := range want {
		if got, ok := TemplateFor(et); !ok || got != tpl {
			t.Errorf("TemplateFor(%s) = %q, %v", et, got, ok)
		}
	}
	for _, et := range []EventType{Expired, Superseded, NoticeSent, Message, ConfigPublished, ChecksDigest} {
		if _, ok := TemplateFor(et); ok {
			t.Errorf("TemplateFor(%s) returned a template", et)
		}
	}
	for _, et := range []EventType{Withdrawn, Expired, Superseded} {
		if !et.IsStop() {
			t.Errorf("%s not a stop", et)
		}
	}
	if Given.IsStop() || !Given.IsConsent() || Message.IsConsent() {
		t.Fatal("IsStop/IsConsent")
	}
	if !ChildBarredByDefault(TargetedAdvertising) || ChildBarredByDefault(NoCategory) {
		t.Fatal("ChildBarredByDefault")
	}
	two := 2
	if (&Purpose{ExpiryReminderDays: &two}).ReminderDays(policy) != 2 || (&Purpose{}).ReminderDays(policy) != 30 {
		t.Fatal("ReminderDays")
	}
}

func TestAllowsPrincipal(t *testing.T) {
	t.Parallel()
	var p Policy
	if !p.AllowsPrincipal("anything") {
		t.Error("no pattern must allow every id")
	}
	p.PrincipalIDPattern = `[a-f0-9]{4}`
	if p.AllowsPrincipal("ab12") {
		t.Error("an uncompiled pattern must allow nothing")
	}
	if err := p.CompilePrincipalPattern(); err != nil {
		t.Fatal(err)
	}
	if !p.AllowsPrincipal("ab12") || p.AllowsPrincipal("ab123") || p.AllowsPrincipal("zz12") {
		t.Error("the pattern must match the whole id")
	}
	p.PrincipalIDPattern = `(unclosed`
	if p.CompilePrincipalPattern() == nil || p.AllowsPrincipal("ab12") {
		t.Error("an invalid pattern must be an error and allow nothing")
	}
}
