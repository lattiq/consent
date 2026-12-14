// Package postgres implements store.Store on Postgres 16+ with pgx v5.
// Migrations are embedded SQL files under migrations/, forward only, run as
// the schema owner; serve connects as the app role, which holds INSERT and
// SELECT only on events and feed. [design sections 4 and 19]
package postgres

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// Options configure the pool.
type Options struct {
	URL        string
	ReplicaURL string // optional; listings, stats and exports
	// MaxConns, MaxConnLifetime and MaxConnIdleTime size each pool, the replica's too. Zero
	// keeps the pgx default.
	MaxConns        int
	MaxConnLifetime time.Duration
	MaxConnIdleTime time.Duration
	// Tracer, if set, returns the tracer for the pool it names ("primary" or "replica"). The
	// tracer sees every query of that pool, and its acquires too if it is a pgxpool.AcquireTracer.
	Tracer func(pool string) pgx.QueryTracer
}

// Postgres is the store. Every method is safe for concurrent use. Reads that
// feed a check, a capture or an artefact go to the primary; ListConsents,
// ChecksOf, DigestDay and ComputeStats read the replica when one is configured.
type Postgres struct {
	primary *pgxpool.Pool
	replica *pgxpool.Pool // primary when no replica is configured
}

var _ store.Store = (*Postgres)(nil)

// ErrUnreachable wraps a failure to reach Postgres at all, as opposed to a schema or settings
// problem. Callers may retry it; the other errors of Open do not go away on retry.
var ErrUnreachable = errors.New("postgres: database unreachable")

// Open connects and verifies the schema version matches this binary. A database that cannot be
// reached gives an error wrapping ErrUnreachable.
func Open(ctx context.Context, o Options) (store.Store, error) {
	primary, err := connect(ctx, o.URL, "primary", o)
	if err != nil {
		return nil, err
	}
	p := &Postgres{primary: primary, replica: primary}
	if o.ReplicaURL != "" {
		if p.replica, err = connect(ctx, o.ReplicaURL, "replica", o); err != nil {
			primary.Close()
			return nil, err
		}
	}
	if err := checkSchema(ctx, primary); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// New wraps pools the caller owns. Tests and embedders that already hold a pool use it; Open is
// the production path. replica may be nil.
func New(primary, replica *pgxpool.Pool) *Postgres {
	if replica == nil {
		replica = primary
	}
	return &Postgres{primary: primary, replica: replica}
}

func connect(ctx context.Context, url, name string, o Options) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if o.MaxConns > 0 {
		cfg.MaxConns = int32(min(o.MaxConns, math.MaxInt32))
	}
	if o.MaxConnLifetime > 0 {
		cfg.MaxConnLifetime = o.MaxConnLifetime
	}
	if o.MaxConnIdleTime > 0 {
		cfg.MaxConnIdleTime = o.MaxConnIdleTime
	}
	if o.Tracer != nil {
		cfg.ConnConfig.Tracer = o.Tracer(name)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		if s := sqlState(err); s != "" && s != "57P03" { // the server answered: bad password, no such database
			return nil, fmt.Errorf("%s pool: %w", name, err)
		}
		return nil, fmt.Errorf("%w: %s pool: %w", ErrUnreachable, name, err)
	}
	return pool, nil
}

// PoolStats reports the state of the primary pool and, when one is configured, the replica pool.
func (p *Postgres) PoolStats() map[string]store.PoolStat {
	out := map[string]store.PoolStat{"primary": poolStat(p.primary)}
	if p.replica != p.primary {
		out["replica"] = poolStat(p.replica)
	}
	return out
}

func poolStat(pool *pgxpool.Pool) store.PoolStat {
	s := pool.Stat()
	return store.PoolStat{Acquired: s.AcquiredConns(), Idle: s.IdleConns(), Max: s.MaxConns(),
		CanceledAcquires: s.CanceledAcquireCount()}
}

// Ping reports whether the primary is reachable.
func (p *Postgres) Ping(ctx context.Context) error { return p.primary.Ping(ctx) }

// Close releases both pools.
func (p *Postgres) Close() {
	p.primary.Close()
	if p.replica != p.primary {
		p.replica.Close()
	}
}

// readOnly runs fn in one REPEATABLE READ READ ONLY transaction on pool, so every statement in fn
// sees one snapshot. [design section 7, step 3]
func readOnly(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

// fenced runs fn in one transaction that first takes the job fence, so job transactions from two
// leaders serialise instead of interleaving. [design section 15]
func (p *Postgres) fenced(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, p.primary, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, store.JobFenceKey); err != nil {
			return err
		}
		return fn(tx)
	})
}

// hashBytes decodes "sha256:<hex>" into the 32 bytes stored in bytea columns.
func hashBytes(h consent.Hash) ([]byte, error) {
	hex32, ok := strings.CutPrefix(string(h), "sha256:")
	if !ok || len(hex32) != 64 {
		return nil, fmt.Errorf("postgres: malformed hash %q", h)
	}
	return hex.DecodeString(hex32)
}

// hashOf is the inverse of hashBytes; nil for a NULL column.
func hashOf(b []byte) *consent.Hash {
	if b == nil {
		return nil
	}
	h := consent.Hash("sha256:" + hex.EncodeToString(b))
	return &h
}

// nullTime maps the zero time to NULL.
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// timeOf maps NULL to the zero time.
func timeOf(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// nullString maps the empty string to NULL.
func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// queryer is what pools, pooled connections and transactions offer for reads.
type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// sqlState is the Postgres error code of err, or "" for any other error.
func sqlState(err error) string {
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		return pgErr.SQLState()
	}
	return ""
}

// isUniqueViolation reports a duplicate key error.
func isUniqueViolation(err error) bool { return sqlState(err) == "23505" }
