package postgres

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lattiq/consent/backend/internal/consent"
)

func TestMigrateConcurrentAndIdempotent(t *testing.T) {
	ctx := context.Background()
	name := createDB(t, true)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pool := newPool(t, name)
			_, errs[i] = MigratePool(ctx, pool, DefaultAppRole)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		must(t, err)
	}
	pool := newPool(t, name)
	var rows, partitions int
	must(t, pool.QueryRow(ctx, `SELECT count(*), max(partitions) FROM schema_migrations`).Scan(&rows, &partitions))
	if rows != 1 || partitions != Partitions {
		t.Fatalf("schema_migrations: %d rows, partitions %d", rows, partitions)
	}
	if _, err := MigratePool(ctx, pool, DefaultAppRole); err != nil {
		t.Fatalf("second run: %v", err)
	}
}

func TestMigrateSchema(t *testing.T) {
	ctx := context.Background()
	pool := newPool(t, createDB(t, false))
	count := func(pattern string) int {
		var n int
		must(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relkind IN ('r', 'p') AND relname ~ $1`, pattern).Scan(&n))
		return n
	}
	if n := count(`^principals_\d\d$`); n != Partitions {
		t.Errorf("principals partitions: %d", n)
	}
	if n := count(`^consents_\d\d$`); n != Partitions {
		t.Errorf("consents partitions: %d", n)
	}
	now := time.Now().UTC()
	for _, m := range []time.Time{now, now.AddDate(0, 1, 0)} {
		parent := checkPartition(m)
		if n := count(`^` + parent + `$`); n != 1 {
			t.Errorf("%s: %d", parent, n)
		}
		if n := count(`^` + parent + `_\d\d$`); n != CheckLeaves {
			t.Errorf("%s leaves: %d", parent, n)
		}
	}
	for _, idx := range []string{"feed_purpose", "feed_to_system", "feed_config", "consents_expiry", "consents_grace",
		"consents_version", "consents_pending", "checks_principal", "checks_at", "pending_acks_age", "idempotency_age"} {
		var n int
		must(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relkind IN ('i', 'I') AND relname = $1`, idx).Scan(&n))
		if n != 1 {
			t.Errorf("index %s: %d", idx, n)
		}
	}
	var leafIndexes int
	must(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relkind = 'i' AND relname ~ '^checks_\d{4}_\d\d_\d\d_principal_id_at_idx$'`).Scan(&leafIndexes))
	if leafIndexes != 2*CheckLeaves {
		t.Errorf("checks_principal built on %d leaves, want %d", leafIndexes, 2*CheckLeaves)
	}
}

func TestMigrateRefusesNewerSchema(t *testing.T) {
	ctx := context.Background()
	name := createDB(t, false)
	pool := newPool(t, name)
	_, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version, partitions) VALUES (99, 64)`)
	must(t, err)
	if _, err := MigratePool(ctx, pool, DefaultAppRole); !errors.Is(err, ErrSchemaNewer) {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := Open(ctx, Options{URL: dbURL(name)}); !errors.Is(err, ErrSchemaNewer) {
		t.Fatalf("open: %v", err)
	}
}

func TestOpenRefusesPendingMigrations(t *testing.T) {
	ctx := context.Background()
	name := createDB(t, true)
	if _, err := Open(ctx, Options{URL: dbURL(name)}); !errors.Is(err, ErrSchemaBehind) {
		t.Fatalf("open blank: %v", err)
	}
	if _, err := Migrate(ctx, dbURL(name), ""); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, Options{URL: dbURL(name), ReplicaURL: dbURL(name), MaxConns: 4})
	must(t, err)
	defer s.Close()
	must(t, s.Ping(ctx))
}

// TestAppRoleCannotAlterEvidence connects as the app role: it appends, logs checks and creates
// a checks partition, and cannot update or delete events or feed. [design sections 4 and 19]
func TestAppRoleCannotAlterEvidence(t *testing.T) {
	ctx := context.Background()
	name := createDB(t, false)
	admin := newPool(t, name)
	_, err := admin.Exec(ctx, `ALTER ROLE consent_app LOGIN PASSWORD 'app'`)
	must(t, err)
	url := "postgres://consent_app:app@" + dbURL(name)[len("postgres://postgres:postgres@"):]
	pool, err := pgxpool.New(ctx, url)
	must(t, err)
	t.Cleanup(pool.Close)
	s := New(pool, nil)

	ev := appendEvent(t, s, "p1", eventOf("given", "marketing"), given("p1", "marketing", "", time.Now(), 0))
	must(t, s.LogChecks(ctx, "crm", time.Now(), []consent.Result{{Principal: "p1", Purpose: "marketing", Valid: true}}))
	must(t, s.EnsureCheckPartition(ctx, time.Now().AddDate(0, 2, 0)))
	must(t, s.Touch(ctx, "crm", 0))

	for _, sql := range []string{
		`UPDATE events SET type = 'declined' WHERE id = $1`,
		`DELETE FROM events WHERE id = $1`,
		`DELETE FROM feed WHERE event_id = $1`,
		`UPDATE feed SET seq = 0 WHERE event_id = $1`,
	} {
		_, err := pool.Exec(ctx, sql, ev.ID)
		if !isPermissionDenied(err) {
			t.Errorf("%s: %v, want permission denied", sql, err)
		}
	}
	if _, err := pool.Exec(ctx, `TRUNCATE events`); !isPermissionDenied(err) {
		t.Errorf("truncate: %v", err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE checks_`+time.Now().UTC().Format("2006_01")); !isSQLState(err, "42501") && !isSQLState(err, "2BP01") {
		t.Errorf("drop checks partition: %v", err)
	}
}

func isPermissionDenied(err error) bool { return isSQLState(err, "42501") }

func isSQLState(err error, code string) bool {
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == code
}
