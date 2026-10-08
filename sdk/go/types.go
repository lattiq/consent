package consent

import "time"

// Actor is who acted. ID is required for guardians and operators.
type Actor struct {
	Type         string        `json:"type"`
	ID           string        `json:"id,omitempty"`
	Verification *Verification `json:"verification,omitempty"`
}

// Verification is a guardian's verification reference. The server records it and does not verify it.
type Verification struct {
	Method    string `json:"method"`
	Place     string `json:"place,omitempty"`
	Reference string `json:"reference"`
}

// RecordedBy names the staff member who submitted a capture.
type RecordedBy struct {
	Subject string `json:"subject"`
}

// NoticeRef pins the notice text a person saw.
type NoticeRef struct {
	ID                string `json:"id"`
	Version           int    `json:"version"`
	Language          string `json:"language"`
	Hash              string `json:"hash"`
	PrivacyPolicyHash string `json:"privacy_policy_hash,omitempty"`
}

// Choice is one purpose decision inside a capture. Choice is "accept" or "decline".
type Choice struct {
	Purpose     string `json:"purpose"`
	Choice      string `json:"choice"`
	Preselected bool   `json:"preselected,omitempty"`
}

// Import marks a consent collected before adoption.
type Import struct {
	Source     string    `json:"source"`
	OriginalAt time.Time `json:"original_at"`
}

// CaptureRequest is the body of Capture. Set IdempotencyKey to control retries;
// when empty the client generates one.
type CaptureRequest struct {
	Principal      string         `json:"principal"`
	ChildOrWard    *bool          `json:"child_or_ward,omitempty"`
	Actor          Actor          `json:"actor"`
	RecordedBy     *RecordedBy    `json:"recorded_by,omitempty"`
	Channel        string         `json:"channel"`
	Method         string         `json:"method"`
	Notice         *NoticeRef     `json:"notice,omitempty"`
	Choices        []Choice       `json:"choices"`
	Import         *Import        `json:"import,omitempty"`
	Custom         map[string]any `json:"custom,omitempty"`
	IdempotencyKey string         `json:"-"`
}

// Event is a stored consent event. Optional members are nil or zero when absent.
type Event struct {
	ID             string         `json:"id"`
	Type           string         `json:"type"`
	At             time.Time      `json:"at"`
	Principal      string         `json:"principal"`
	N              int64          `json:"n"`
	Prev           *string        `json:"prev"`
	ConfigVersion  int            `json:"config_version"`
	System         string         `json:"system"`
	Purpose        string         `json:"purpose,omitempty"`
	PurposeVersion int            `json:"purpose_version,omitempty"`
	Choice         string         `json:"choice,omitempty"`
	Notice         *NoticeRef     `json:"notice,omitempty"`
	Channel        string         `json:"channel,omitempty"`
	Method         string         `json:"method,omitempty"`
	Actor          *Actor         `json:"actor,omitempty"`
	RecordedBy     *RecordedBy    `json:"recorded_by,omitempty"`
	ChildOrWard    bool           `json:"child_or_ward,omitempty"`
	Preselected    bool           `json:"preselected,omitempty"`
	StaleNotice    bool           `json:"stale_notice,omitempty"`
	Import         *Import        `json:"import,omitempty"`
	Custom         map[string]any `json:"custom,omitempty"`
	GraceEnds      *time.Time     `json:"grace_ends,omitempty"`
	Template       string         `json:"template,omitempty"`
	Language       string         `json:"language,omitempty"`
	ToSystem       string         `json:"to_system,omitempty"`
	AcknowledgedID string         `json:"event,omitempty"`
	Text           string         `json:"text,omitempty"`
	Version        int            `json:"version,omitempty"`
	Hash           string         `json:"hash,omitempty"`
	By             string         `json:"by,omitempty"`
}

// ArtefactPurpose is the state of one purpose in an artefact.
type ArtefactPurpose struct {
	Label                    string     `json:"label"`
	State                    string     `json:"state"`
	Valid                    bool       `json:"valid"`
	Basis                    string     `json:"basis,omitempty"`
	Reason                   string     `json:"reason,omitempty"`
	Until                    *time.Time `json:"until,omitempty"`
	LegalBasis               string     `json:"legal_basis"`
	Clause                   string     `json:"clause,omitempty"`
	PurposeVersion           int        `json:"purpose_version,omitempty"`
	Notice                   *NoticeRef `json:"notice,omitempty"`
	Since                    *time.Time `json:"since,omitempty"`
	Expires                  *time.Time `json:"expires,omitempty"`
	GraceEnds                *time.Time `json:"grace_ends,omitempty"`
	ReaskAfter               *time.Time `json:"reask_after,omitempty"`
	Channel                  string     `json:"channel,omitempty"`
	StaleNotice              bool       `json:"stale_notice,omitempty"`
	NoticePending            bool       `json:"notice_pending,omitempty"`
	ContinuesAfterWithdrawal string     `json:"continues_after_withdrawal,omitempty"`
}

// Chain is the position and head hash of a principal's event chain.
type Chain struct {
	N    int64   `json:"n"`
	Head *string `json:"head"`
}

// Artefact is the signed current state of one principal.
type Artefact struct {
	Schema    string `json:"schema"`
	Fiduciary struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"fiduciary"`
	Principal     string                     `json:"principal"`
	ChildOrWard   bool                       `json:"child_or_ward"`
	AsOf          time.Time                  `json:"as_of"`
	Chain         Chain                      `json:"chain"`
	ConfigVersion int                        `json:"config_version"`
	Purposes      map[string]ArtefactPurpose `json:"purposes"`
	Signature     string                     `json:"signature"`
}

// CaptureResult is the response to Capture.
type CaptureResult struct {
	Events   []Event  `json:"events"`
	Artefact Artefact `json:"artefact"`
}

// CheckResult answers one principal and purpose. Reason is set when Valid is false;
// Basis and Until when it is true.
type CheckResult struct {
	Principal string     `json:"principal"`
	Purpose   string     `json:"purpose"`
	Valid     bool       `json:"valid"`
	Basis     string     `json:"basis,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

// NoticeSentRequest records that the s.5(2) notice was sent. IdempotencyKey is optional.
type NoticeSentRequest struct {
	Notice         NoticeRef   `json:"notice"`
	Channel        string      `json:"channel"`
	Actor          Actor       `json:"actor"`
	RecordedBy     *RecordedBy `json:"recorded_by,omitempty"`
	IdempotencyKey string      `json:"-"`
}

// NoticeSentResult is the response to NoticeSent. Cleared lists purposes whose notice_pending was cleared.
type NoticeSentResult struct {
	Event   Event    `json:"event"`
	Cleared []string `json:"cleared"`
}

// NoticePurpose describes a purpose a notice covers.
type NoticePurpose struct {
	ID          string   `json:"id"`
	Version     int      `json:"version"`
	Mandatory   bool     `json:"mandatory"`
	LegalBasis  string   `json:"legal_basis"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	DataItems   []string `json:"data_items"`
}

// Notice is a rendered notice: the text exactly as published and the hash a capture must submit.
type Notice struct {
	ID                  string            `json:"id"`
	Version             int               `json:"version"`
	Language            string            `json:"language"`
	Languages           []string          `json:"languages"`
	Hash                string            `json:"hash"`
	PrivacyPolicyHash   string            `json:"privacy_policy_hash,omitempty"`
	Text                string            `json:"text"`
	DisplayPlaceholders []string          `json:"display_placeholders"`
	Purposes            []NoticePurpose   `json:"purposes"`
	Links               map[string]string `json:"links"`
	Policy              struct {
		PreselectOptional       bool `json:"preselect_optional"`
		ExplicitAcceptMandatory bool `json:"explicit_accept_mandatory"`
	} `json:"policy"`
	Current bool `json:"current"`
}

// FeedEntry is one change feed item. AckRequired is true for stop events that
// the caller must acknowledge once it has stopped processing.
type FeedEntry struct {
	Seq         int64 `json:"seq"`
	AckRequired bool  `json:"ack_required"`
	Event       Event `json:"event"`
}

// FeedPage is one read of the feed. NextCursor is never null; store it and pass
// it to the next read. Head is the highest sequence number assigned.
type FeedPage struct {
	Items      []FeedEntry `json:"items"`
	NextCursor int64       `json:"next_cursor"`
	Head       int64       `json:"head"`
}

// AckResult is the response to Ack. Rejected lists ids that were not pending for this system.
type AckResult struct {
	Acknowledged int      `json:"acknowledged"`
	Rejected     []string `json:"rejected"`
}
