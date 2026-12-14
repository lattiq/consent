package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Partitions is the hash partition count of principals and consents, fixed at install and
// recorded in schema_migrations. [design sections 4 and 16]
const Partitions = 64

// CheckLeaves is the hash partition count inside each monthly checks partition.
const CheckLeaves = 16

// DefaultAppRole is the role serve connects as. [design section 4]
const DefaultAppRole = "consent_app"

// migrateLockKey serialises concurrent Migrate runs; distinct from the leader and fence keys.
const migrateLockKey int64 = 0x4d494752 // 'MIGR'

// ErrSchemaNewer is returned when the database schema is ahead of this binary. [design section 19]
var ErrSchemaNewer = errors.New("postgres: database schema is newer than this binary")

// ErrSchemaBehind is returned by Open when migrations are pending.
var ErrSchemaBehind = errors.New("postgres: database schema is behind this binary; run consent migrate")

// Migrate applies pending migrations, grants appRole its privileges (never UPDATE,
// DELETE or TRUNCATE on events and feed), and returns the resulting schema version.
func Migrate(ctx context.Context, url, appRole string) (int, error) {
	pool, err := connect(ctx, url, "primary", Options{MaxConns: 2})
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	return MigratePool(ctx, pool, appRole)
}

// MigratePool is Migrate on a pool the caller owns, connected as the schema owner. It is safe to
// run from several processes at once: runs serialise on an advisory lock, and each applies only
// what the previous left pending. It refuses a database whose schema is newer than it knows.
func MigratePool(ctx context.Context, pool *pgxpool.Pool, appRole string) (int, error) {
	if appRole == "" {
		appRole = DefaultAppRole
	}
	known, err := migrations()
	if err != nil {
		return 0, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrateLockKey); err != nil {
		return 0, err
	}
	// If the unlock fails the session lock still ends when the connection does.
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, migrateLockKey)
	}()

	current, err := schemaVersion(ctx, conn)
	if err != nil {
		return 0, err
	}
	latest := known[len(known)-1].version
	if current > latest {
		return current, fmt.Errorf("%w: database at %d, binary knows %d", ErrSchemaNewer, current, latest)
	}
	for _, m := range known[current:] {
		if err := apply(ctx, conn, m); err != nil {
			return current, fmt.Errorf("postgres: migration %d: %w", m.version, err)
		}
		current = m.version
	}
	if err := grant(ctx, conn, appRole); err != nil {
		return current, err
	}
	return current, nil
}

type migration struct {
	version int
	sql     string
}

// migrations lists the embedded files in version order and checks they are dense from 1.
func migrations() ([]migration, error) {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var ms []migration
	for _, e := range entries {
		n, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(n)
		if !ok || err != nil || !strings.HasSuffix(e.Name(), ".sql") {
			return nil, fmt.Errorf("postgres: bad migration file name %q", e.Name())
		}
		body, err := migrationFiles.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		ms = append(ms, migration{version: v, sql: string(body)})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })
	for i, m := range ms {
		if m.version != i+1 {
			return nil, fmt.Errorf("postgres: migrations are not dense at %d", m.version)
		}
	}
	return ms, nil
}

// schemaVersion is the highest applied version; 0 before the first migration.
func schemaVersion(ctx context.Context, q queryer) (int, error) {
	var v int
	err := q.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&v)
	if err != nil && isUndefinedTable(err) {
		return 0, nil
	}
	return v, err
}

// apply runs one migration and records it in a single transaction.
func apply(ctx context.Context, conn *pgxpool.Conn, m migration) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, m.sql); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, partitions) VALUES ($1, $2)`, m.version, Partitions)
		return err
	})
}

// grant gives appRole what serve needs and nothing that could alter evidence: SELECT and INSERT on
// events and feed, with UPDATE, DELETE and TRUNCATE revoked; full DML elsewhere; EXECUTE on the
// partition function; SELECT on schema_migrations so Open can verify the version. The role is
// created NOLOGIN if absent; the operator sets its password. Access to partitions goes through the
// parent, whose privileges are the ones checked, so new monthly checks partitions need no grant.
func grant(ctx context.Context, conn *pgxpool.Conn, appRole string) error {
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, appRole).Scan(&exists); err != nil {
		return err
	}
	// Role names cannot be bound as parameters; appRole comes from the operator's --app-role
	// flag, never from a request, and Sanitize quotes it as an identifier.
	role := pgx.Identifier{appRole}.Sanitize()
	stmts := []string{
		`GRANT SELECT, INSERT ON events, feed TO ` + role,
		`REVOKE UPDATE, DELETE, TRUNCATE ON events, feed FROM ` + role,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON principals, unsequenced, consents, checks, pending_acks, acks, feed_cursors, config_versions, api_keys, signing_keys, idempotency, stats TO ` + role,
		`GRANT SELECT ON schema_migrations TO ` + role,
		`GRANT EXECUTE ON FUNCTION ensure_check_partition(date) TO ` + role,
	}
	if !exists {
		stmts = append([]string{`CREATE ROLE ` + role + ` NOLOGIN`}, stmts...)
	}
	for _, s := range stmts {
		if _, err := conn.Exec(ctx, s); err != nil {
			return fmt.Errorf("postgres: grant to %s: %w", appRole, err)
		}
	}
	return nil
}

// checkSchema makes Open refuse a database that is ahead of or behind this binary.
func checkSchema(ctx context.Context, pool *pgxpool.Pool) error {
	known, err := migrations()
	if err != nil {
		return err
	}
	current, err := schemaVersion(ctx, pool)
	if err != nil {
		return err
	}
	latest := known[len(known)-1].version
	switch {
	case current > latest:
		return fmt.Errorf("%w: database at %d, binary knows %d", ErrSchemaNewer, current, latest)
	case current < latest:
		return fmt.Errorf("%w: database at %d, binary knows %d", ErrSchemaBehind, current, latest)
	}
	return nil
}

func isUndefinedTable(err error) bool { return sqlState(err) == "42P01" }
