package config

import (
	"fmt"
	"math"

	"github.com/goccy/go-yaml"

	"github.com/lattiq/consent/backend/defaults"
	"github.com/lattiq/consent/backend/internal/consent"
)

// DefaultsName is the only value of policy.defaults.
const DefaultsName = "dpdpa"

// DPDPADefaults is defaults/dpdpa.yaml decoded: the policy a config starts from, the default
// channel labels and the notice checks every rendered notice must pass. [PRD section 2, R.3]
type DPDPADefaults struct {
	Policy       consent.Policy
	Channels     []consent.Channel
	NoticeChecks []NoticeCheck
}

// NoticeCheck is one R.3 check from the defaults file: the validator it names and the clause it enforces.
type NoticeCheck struct {
	ID     string `yaml:"id"`
	Clause string `yaml:"clause"`
	Check  string `yaml:"check"`
	Link   string `yaml:"link"`
}

type defaultsDoc struct {
	Policy map[string]struct {
		Value any `yaml:"value"`
	} `yaml:"policy"`
	Channels struct {
		Values []consent.Channel `yaml:"values"`
	} `yaml:"channels"`
	NoticeChecks []NoticeCheck `yaml:"notice_checks"`
}

// Defaults is the embedded defaults file. A broken file is a build error, found by the package tests.
var Defaults = mustDefaults()

func mustDefaults() DPDPADefaults {
	d, err := ParseDefaults(defaults.DPDPA)
	if err != nil {
		panic(err)
	}
	return d
}

// ParseDefaults decodes a defaults document.
func ParseDefaults(data []byte) (DPDPADefaults, error) {
	var doc defaultsDoc
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return DPDPADefaults{}, fmt.Errorf("defaults: %w", err)
	}
	var d DPDPADefaults
	for key, dst := range map[string]*bool{
		"preselect_optional":        &d.Policy.PreselectOptional,
		"explicit_accept_mandatory": &d.Policy.ExplicitAcceptMandatory,
		"mapped_systems_only":       &d.Policy.MappedSystemsOnly,
	} {
		v, ok := doc.Policy[key].Value.(bool)
		if !ok {
			return DPDPADefaults{}, fmt.Errorf("defaults: policy.%s must be a boolean", key)
		}
		*dst = v
	}
	for key, dst := range map[string]*int{
		"reask_after_decline_days": &d.Policy.ReaskAfterDeclineDays,
		"superseded_grace_days":    &d.Policy.SupersededGraceDays,
		"expiry_reminder_days":     &d.Policy.ExpiryReminderDays,
	} {
		v, ok := intValue(doc.Policy[key].Value)
		if !ok {
			return DPDPADefaults{}, fmt.Errorf("defaults: policy.%s must be an integer", key)
		}
		*dst = v
	}
	mode, ok := doc.Policy["old_notice_capture"].Value.(string)
	if !ok || (mode != string(consent.AcceptAndFlag) && mode != string(consent.Refuse)) {
		return DPDPADefaults{}, fmt.Errorf("defaults: policy.old_notice_capture must be accept_and_flag or refuse")
	}
	d.Policy.OldNoticeCapture = consent.OldNoticeCapture(mode)
	d.Channels = doc.Channels.Values
	d.NoticeChecks = doc.NoticeChecks
	if len(d.Channels) == 0 || len(d.NoticeChecks) == 0 {
		return DPDPADefaults{}, fmt.Errorf("defaults: channels and notice_checks are required")
	}
	return d, nil
}

func intValue(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case uint64:
		return int(n), n <= math.MaxInt
	case float64:
		return int(n), n == float64(int(n))
	}
	return 0, false
}

// ChannelSet returns the labels a capture may use: the defaults plus the file's own. [CAP-6]
func (f *File) ChannelSet() map[consent.Channel]bool {
	set := make(map[consent.Channel]bool, len(Defaults.Channels)+len(f.Channels))
	for _, c := range Defaults.Channels {
		set[c] = true
	}
	for _, c := range f.Channels {
		set[consent.Channel(c)] = true
	}
	return set
}
