// Package store defines the persistence interface the engine and jobs use.
// There is one implementation, store/postgres. Every method is safe for
// concurrent use. Reads that feed a check or an artefact go to the primary.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
)

var (
	// ErrNotFound is returned for a missing row.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict is returned when previous_version does not match or an idempotency key is reused with a different body.
	ErrConflict = errors.New("store: conflict")
	// ErrInProgress is returned by Begin when the same idempotency key is still being processed.
	ErrInProgress = errors.New("store: request in progress")
)

// Advisory lock keys. The leader lock is session-level on a dedicated
// connection; the fence is transaction-level on pool connections and must be
// a different key, or job transactions would block on the leader's own lock.
const (
	LeaderLockKey int64 = 0x434f4e53
	JobFenceKey   int64 = 0x434f4e54
)

// LeaseCheckEvery is how often a leader verifies its lock connection is alive.
const LeaseCheckEvery = 5 * time.Second

// FeedWindow bounds one feed read: at most this many sequence numbers past the cursor. [design section 8]
const FeedWindow int64 = 100000

// IdempotencyReclaim is how old an in-flight idempotency row must be before Begin treats it as
// abandoned (the instance died before commit) and takes it over. [design sections 7 and 17]
const IdempotencyReclaim = 60 * time.Second

// Store is the whole persistence surface.
type Store interface {
	Principals
	Chains
	Checks
	Feed
	Configs
	Keys
	Idempotency
	Jobs
	config.Source

	// Ping reports whether the primary is reachable.
	Ping(ctx context.Context) error
	Close()
}

// Principals reads the projection the check path and artefact use.
type Principals interface {
	// Principal returns nil, nil when the principal has no events.
	Principal(ctx context.Context, id string) (*consent.Principal, error)
	// Snapshot returns the principals that exist among ids and the consent rows for ids x purposes,
	// read in one REPEATABLE READ transaction so both come from one snapshot. Absent rows mean never asked.
	Snapshot(ctx context.Context, ids []string, purposes []consent.ID) (map[string]*consent.Principal, []consent.Consent, error)
	// ConsentsOf returns every row for one principal.
	ConsentsOf(ctx context.Context, principal string) ([]consent.Consent, error)
	// ListConsents pages rows for a purpose by visible state and flags. The store maps State to a predicate
	// over stored columns (design section 6, state to predicate table). Served from a replica when configured.
	ListConsents(ctx context.Context, f ListFilter, cursor string, limit int) ([]consent.Consent, string, time.Time, error)
}

// Supersession gives the lowest version of a purpose that no later needs_reconsent version
// supersedes, 0 when none does. config.History implements it.
type Supersession interface {
	SupersededBelow(purpose consent.ID) int
}

// ListFilter selects consent rows for the compliance listing. [MAN-5, CAP-7]
type ListFilter struct {
	Purpose consent.ID
	// State is the visible state to list; empty lists every state. NeverAsked is not listable: the listing
	// covers principals with a row. The store maps it to predicates: active = base given AND not expired AND
	// grace_ends IS NULL AND purpose_version >= SupersededBelow; superseded = base superseded OR (base given AND
	// grace_ends IS NOT NULL AND not expired); expired = base expired OR (base given AND expires_at <= now);
	// declined and withdrawn = base.
	State consent.State
	// SupersededBelow is the lowest purpose version with no later needs_reconsent version; the engine takes it
	// from the config history. 0 when no version of the purpose needs re-consent.
	SupersededBelow int
	NoticePending   *bool
	StaleNotice     *bool
}

// Chains appends events. Append serialises all writers for one principal and
// commits events, projection changes, the feed queue row, the chain head and the
// finished idempotency row atomically.
type Chains interface {
	// Append locks the principal with INSERT ... ON CONFLICT (id) DO UPDATE SET id = excluded.id RETURNING,
	// which creates the row if absent and locks it either way, then calls fn with the locked state and
	// writes what fn returns. fn runs inside the transaction; it must not block on I/O. A nil WriteSet
	// commits nothing: jobs return nil when the row's event_id no longer matches their candidate or
	// Derive no longer qualifies it. When WriteSet.Idempotency is set, Append updates that in-flight
	// row with the status and body inside the same transaction, so the events and the stored response
	// commit in one step. [design sections 7 and 15]
	Append(ctx context.Context, principal string, fn AppendFunc) error
	// Events pages a principal's events in chain order from n > after.
	Events(ctx context.Context, principal string, after int64, limit int) ([]consent.Event, error)
	// AllEvents returns the whole chain, for exports.
	AllEvents(ctx context.Context, principal string) ([]consent.Event, error)
}

// AppendFunc computes the write set given the locked principal and its current rows.
type AppendFunc func(p *consent.Principal, rows []consent.Consent) (*WriteSet, error)

// WriteSet is what one Append commits.
type WriteSet struct {
	Events      []consent.Event    // n and prev already set by the engine, in order; each also queued for the sequencer
	Upserts     []consent.Consent  // consents rows to insert or replace
	Principal   consent.Principal  // new head, n, flag, lang
	Idempotency *IdempotencyFinish // finished idempotency row, written in the same transaction; nil when the request sent no key
	// Config is the config version a publish inserts with its config_published event on the
	// fiduciary chain, so the version row and the event commit in one step; nil otherwise. The
	// store refuses the write with ErrConflict when Config.Number is already published, which is
	// how two publishes racing on the same previous_version resolve. [design section 9]
	Config *config.Version
}

// IdempotencyFinish is the finished idempotency row Append writes with the events. [design sections 7 and 22.20]
type IdempotencyFinish struct {
	Scope       string // system id or OIDC subject
	Key         string
	RequestHash []byte
	Status      int
	Body        []byte
}

// Checks logs validity reads and pages them back.
type Checks interface {
	// LogChecks inserts one row per result. The caller sends the response only after this returns nil.
	LogChecks(ctx context.Context, system consent.ID, at time.Time, results []consent.Result) error
	ChecksOf(ctx context.Context, principal string, from, to time.Time, cursor string, limit int) ([]CheckRecord, string, error)
	// DigestDay hashes the rows of the closed UTC day (bounds midnight to midnight UTC) in
	// (at, system, principal, purpose) order, encoding each at as UTC RFC 3339 with microseconds. [design section 11]
	DigestDay(ctx context.Context, day time.Time) (Digest, error)
	// HasDigest reports whether a checks_digest event for day exists on the fiduciary chain.
	HasDigest(ctx context.Context, day time.Time) (bool, error)
}

// CheckRecord is one logged check.
type CheckRecord struct {
	At        time.Time      `json:"at"`
	System    consent.ID     `json:"system"`
	Principal string         `json:"-"`
	Purpose   consent.ID     `json:"purpose"`
	Valid     bool           `json:"valid"`
	Reason    consent.Reason `json:"reason,omitempty"`
}

// Digest is the body of a checks_digest event.
type Digest struct {
	Day       string // YYYY-MM-DD, UTC
	Partition string // monthly parent checks_YYYY_MM holding the day
	Count     int64
	Hash      consent.Hash
}

// Feed reads sequenced events and records acknowledgements. [WDR-6]
type Feed interface {
	// Read returns events with cursor < seq <= cursor + FeedWindow matching f, in seq order, the next
	// cursor (seq of the last item on a full page, else min(head, cursor + FeedWindow)) and the head.
	Read(ctx context.Context, cursor int64, limit int, f FeedFilter) (items []consent.Sequenced, next, head int64, err error)
	// Touch records the cursor served to a system.
	Touch(ctx context.Context, system consent.ID, cursor int64) error
	// Ack records acknowledgements and deletes the matching pending_acks rows. An id already acknowledged
	// counts as acknowledged; ids neither pending nor acknowledged for the system are returned.
	Ack(ctx context.Context, system consent.ID, events []string) (rejected []string, err error)
	// Systems returns cursor, lag and unacknowledged counts per system from feed_cursors and pending_acks.
	Systems(ctx context.Context, systems []consent.ID, overdue time.Duration) ([]SystemStatus, int64, error)
}

// FeedFilter selects what one system may see: consent events on its purposes,
// every config_published event, and message events addressed to it.
type FeedFilter struct {
	Purposes []consent.ID
	ToSystem consent.ID
}

// SystemStatus is one row of the systems view.
type SystemStatus struct {
	System         consent.ID
	Cursor         *int64
	LastReadAt     time.Time
	Lag            int64
	Unacked        int64
	UnackedOverdue int64
	OldestUnacked  time.Time
}

// Configs stores immutable versions.
type Configs interface {
	// Publish stores v with Number = previous+1 and the config_published event; ErrConflict if previous is not current.
	Publish(ctx context.Context, previous int, v config.Version, ev consent.Event) (*config.Version, error)
	Version(ctx context.Context, n int) (*config.Version, error)
}

// Keys resolves credentials and signing keys.
type Keys interface {
	// APIKey returns the key whose id and secret hash match; ErrNotFound otherwise, including revoked.
	APIKey(ctx context.Context, id string, secretHash []byte) (*APIKey, error)
	CreateAPIKey(ctx context.Context, k APIKey) error
	RevokeAPIKey(ctx context.Context, id string) error
	SigningKeys(ctx context.Context) ([]SigningKey, error)
	AddSigningKey(ctx context.Context, k SigningKey) error
	// RetireSigningKey sets retired_at; documents dated at or after it no longer verify under kid.
	RetireSigningKey(ctx context.Context, kid string, at time.Time) error
}

// APIKey is a system credential. [design section 13]
type APIKey struct {
	ID         string
	System     consent.ID
	SecretHash []byte
	Scopes     []string
	CreatedAt  time.Time
	RevokedAt  time.Time
}

// SigningKey is a public Ed25519 key with its kid and validity window.
type SigningKey struct {
	KID       string
	PublicKey []byte
	CreatedAt time.Time
	RetiredAt time.Time // zero while active
}

// Idempotency stores first responses for 24 hours. [design section 4, section 7, section 22.20]
type Idempotency interface {
	// Begin autocommits an in-flight row, so a concurrent duplicate is refused at once. It returns (nil, nil)
	// when the key is new and this caller owns it, or when an in-flight row older than IdempotencyReclaim
	// was abandoned and this caller took it over; the stored response when the key completed with the same
	// requestHash; ErrConflict when it was seen with a different hash; ErrInProgress when another request
	// with the key is still running. Callers never wait on ErrInProgress.
	Begin(ctx context.Context, scope, key string, requestHash []byte) (*Stored, error)
	// Finish stores the response on the in-flight row for writes that do not go through Append, which is
	// only POST /feed/acks. Captures and notice-sent finish through WriteSet.Idempotency inside Append.
	Finish(ctx context.Context, scope, key string, s Stored) error
	// Abandon deletes the in-flight row after a failed or refused request so a retry can run.
	Abandon(ctx context.Context, scope, key string) error
}

// Stored is a replayable response.
type Stored struct {
	Status int
	Body   []byte
}

// Jobs are the leader's batch operations. Every method that writes runs in one transaction that first
// takes pg_advisory_xact_lock(JobFenceKey), so two leaders serialise. Each processes at most limit rows
// and returns how many it touched. [design section 15]
type Jobs interface {
	// TryLead acquires the leader advisory lock on a dedicated connection. It returns a nil lease when
	// another instance leads. The lease context ends when release is called, when ctx ends, or when the
	// lock is lost, so work run under it stops leading the moment the lock is gone.
	TryLead(ctx context.Context) (lease context.Context, release func(), err error)
	// Sequence drains the unsequenced queue into feed in (at, event_id) order and writes a pending_acks
	// row for each stop event per system in systemsByPurpose for its purpose.
	Sequence(ctx context.Context, limit int, systemsByPurpose map[consent.ID][]consent.ID) (int, error)
	// ExpiredCandidates returns given rows whose expires_at <= now.
	ExpiredCandidates(ctx context.Context, now time.Time, limit int) ([]consent.Consent, error)
	// StampGrace sets grace_ends on given rows of purpose with purpose_version < below and no grace_ends yet.
	// It is a bulk predicate UPDATE that appends no event and does not go through Append: it is safe without
	// the principal lock because the predicate re-selects the row at update time. [design section 15]
	StampGrace(ctx context.Context, purpose consent.ID, below int, graceEnds time.Time, limit int) (int, error)
	// GraceEndedCandidates returns given rows whose grace_ends <= now.
	GraceEndedCandidates(ctx context.Context, now time.Time, limit int) ([]consent.Consent, error)
	// ReminderCandidates returns given rows not yet reminded that are superseded (grace_ends set) or expire by before.
	ReminderCandidates(ctx context.Context, before time.Time, limit int) ([]consent.Consent, error)
	// PurgeIdempotency deletes idempotency rows older than before.
	PurgeIdempotency(ctx context.Context, before time.Time, limit int) (int, error)
	// ComputeStats computes the snapshot and stores it; LatestStats returns the newest.
	ComputeStats(ctx context.Context, now time.Time, purposes []consent.Purpose, systems []consent.ID, pol consent.Policy, sup Supersession) (*Stats, error)
	LatestStats(ctx context.Context) (*Stats, error)
	// EnsureCheckPartition creates the checks partition covering month and its 16 hash leaves if missing.
	EnsureCheckPartition(ctx context.Context, month time.Time) error
}

// Stats is the hourly snapshot body. [Monitor, MAN-5, WDR-6]
type Stats struct {
	AsOf           time.Time
	ConfigVersion  int
	Purposes       map[consent.ID]PurposeStats
	Channels30d    map[consent.Channel]map[consent.EventType]int64
	Unacknowledged map[consent.ID]int64 // pending stop acks per system
}

// PurposeStats are counts for one purpose.
type PurposeStats struct {
	ByState                map[consent.State]int64
	StaleNotice            int64
	NoticePending          int64
	ExpiringWithinReminder int64
	NeedsReconsent         int64
}

// PoolStat is a snapshot of one connection pool.
type PoolStat struct {
	Acquired, Idle, Max int32
	// EmptyAcquires counts acquires that had to wait because no idle connection was free.
	EmptyAcquires int64
	// AcquireWait is the total time spent waiting in acquires.
	AcquireWait time.Duration
}

// PoolStatter is implemented by stores that hold connection pools, keyed "primary" and
// "replica". The metrics collector reads it when present.
type PoolStatter interface {
	PoolStats() map[string]PoolStat
}
