package consent

import "time"

// EventType enumerates every event. [STO-1, STO-5, CAP-7]
type EventType string

const (
	Given           EventType = "given"
	Declined        EventType = "declined"
	Changed         EventType = "changed"
	Renewed         EventType = "renewed"
	Withdrawn       EventType = "withdrawn"
	Expired         EventType = "expired"
	Superseded      EventType = "superseded"
	Imported        EventType = "imported"
	NoticeSent      EventType = "notice_sent"
	Message         EventType = "message"
	ConfigPublished EventType = "config_published"
	ChecksDigest    EventType = "checks_digest"
)

// IsStop reports whether downstream systems must acknowledge the event. [WDR-6]
func (t EventType) IsStop() bool {
	return t == Withdrawn || t == Expired || t == Superseded
}

// IsConsent reports whether the event records a choice and carries the consent fields. [STO-1]
func (t EventType) IsConsent() bool {
	switch t {
	case Given, Declined, Changed, Renewed, Withdrawn, Imported:
		return true
	}
	return false
}

// Message templates, one per consent event type plus the two reminders. [design section 14]
const (
	TemplateConsentGiven        = "consent_given"
	TemplateConsentDeclined     = "consent_declined"
	TemplateConsentChanged      = "consent_changed"
	TemplateConsentRenewed      = "consent_renewed"
	TemplateWithdrawalEffective = "withdrawal_effective"
	TemplateExpiryReminder      = "expiry_reminder"
	TemplateReconsentNeeded     = "reconsent_needed"
)

// Templates lists every message template name.
var Templates = []string{
	TemplateConsentGiven, TemplateConsentDeclined, TemplateConsentChanged, TemplateConsentRenewed,
	TemplateWithdrawalEffective, TemplateExpiryReminder, TemplateReconsentNeeded,
}

// TemplateFor names the message a consent event triggers; false for events that trigger none. [design section 14]
func TemplateFor(t EventType) (string, bool) {
	switch t {
	case Given, Imported:
		return TemplateConsentGiven, true
	case Declined:
		return TemplateConsentDeclined, true
	case Changed:
		return TemplateConsentChanged, true
	case Renewed:
		return TemplateConsentRenewed, true
	case Withdrawn:
		return TemplateWithdrawalEffective, true
	}
	return "", false
}

// NoticeRef binds an event to the exact text the person saw. [STO-7]
type NoticeRef struct {
	ID                ID       `json:"id"`
	Version           int      `json:"version"`
	Language          Language `json:"language"`
	Hash              Hash     `json:"hash"`
	PrivacyPolicyHash Hash     `json:"privacy_policy_hash,omitempty"`
}

// Import marks a consent collected before adoption. [CAP-7]
type Import struct {
	Source     string    `json:"source"`
	OriginalAt time.Time `json:"original_at"`
}

// RecordedBy names the staff member whose session or branch app submitted a
// capture or a notice_sent, separate from the actor who chose. [STO-6, design section 13]
type RecordedBy struct {
	Subject string `json:"subject"`
}

// Event is the hashed document. Field order here is irrelevant; JCS sorts keys.
// Optional members are omitted, never null: a stored document never contains
// "notice": null, "import": null, "recorded_by": null or "custom": {}. Prev is
// the one nullable member and is always present. [STO-2, design section 5]
type Event struct {
	ID            string    `json:"id"`
	Type          EventType `json:"type"`
	At            time.Time `json:"at"`
	Principal     string    `json:"principal"`
	N             int64     `json:"n"`
	Prev          *Hash     `json:"prev"`
	ConfigVersion int       `json:"config_version"`
	System        string    `json:"system"`

	// Consent events.
	Purpose        ID          `json:"purpose,omitempty"`
	PurposeVersion int         `json:"purpose_version,omitempty"`
	Choice         Choice      `json:"choice,omitempty"`
	Notice         *NoticeRef  `json:"notice,omitempty"`
	Channel        Channel     `json:"channel,omitempty"`
	Method         Method      `json:"method,omitempty"`
	Actor          *Actor      `json:"actor,omitempty"`
	RecordedBy     *RecordedBy `json:"recorded_by,omitempty"`
	ChildOrWard    *bool       `json:"child_or_ward,omitempty"`
	Preselected    *bool       `json:"preselected,omitempty"`
	StaleNotice    *bool       `json:"stale_notice,omitempty"`
	Import         *Import     `json:"import,omitempty"`
	Custom         Custom      `json:"custom,omitempty"`

	// superseded
	GraceEnds *time.Time `json:"grace_ends,omitempty"`

	// message (Purpose is shared with consent events)
	Template string   `json:"template,omitempty"`
	Language Language `json:"language,omitempty"`
	ToSystem ID       `json:"to_system,omitempty"`
	Event    string   `json:"event,omitempty"` // acknowledged event id; absent for reminders
	Text     string   `json:"text,omitempty"`

	// config_published (Hash is shared with checks_digest)
	Version int    `json:"version,omitempty"`
	Hash    Hash   `json:"hash,omitempty"`
	By      string `json:"by,omitempty"`

	// checks_digest [design section 11]
	Day       string `json:"day,omitempty"`       // closed UTC day, YYYY-MM-DD, bounds midnight to midnight UTC
	Partition string `json:"partition,omitempty"` // monthly parent checks_YYYY_MM holding the rows
	Count     *int64 `json:"count,omitempty"`
}

// JobSystem is the system id on events the engine writes on its own behalf. [design section 5]
const JobSystem = "consent"

// Sequenced is a feed entry: an event with its feed position. The position is
// never part of the event document.
type Sequenced struct {
	Seq   int64
	Event Event
}

// EventFor derives the event type from the prior state and the choice. [design section 5]
//
//	prior state               accept     decline
//	never asked               given      declined
//	declined                  given      declined
//	withdrawn                 given      declined
//	active, duration          renewed    withdrawn
//	active, until withdrawn   changed    withdrawn
//	superseded                given      declined
//	expired                   renewed    declined
func EventFor(prior State, hasDuration bool, c Choice) EventType {
	switch prior {
	case Active:
		if c == Decline {
			return Withdrawn
		}
		if hasDuration {
			return Renewed
		}
		return Changed
	case StateExpired:
		if c == Accept {
			return Renewed
		}
		return Declined
	}
	if c == Accept {
		return Given
	}
	return Declined
}
