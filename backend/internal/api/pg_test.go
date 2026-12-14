package api

// The contract test runs against one embedded Postgres 16 per package run, the pattern of the
// store package's tests: the schema is migrated once into a template database and every test
// clones it. The first run downloads the Postgres binary into ~/.embedded-postgres-go.

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lattiq/consent/backend/internal/store"
	"github.com/lattiq/consent/backend/internal/store/postgres"
)

const templateDB = "clm_api_template"

var (
	serverURL string // ".../postgres"; databases are created from here
	dbSeq     atomic.Int64
)

func TestMain(m *testing.M) { os.Exit(runMain(m)) }

func runMain(m *testing.M) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	runtime, err := os.MkdirTemp("", "clm-api-pg-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(runtime)
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V16).Port(uint32(port)).
		BinariesPath(filepath.Join(home, ".embedded-postgres-go", "extracted")).
		RuntimePath(filepath.Join(runtime, "run")).DataPath(filepath.Join(runtime, "data")).
		Logger(io.Discard))
	if err := pg.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "embedded postgres:", err)
		return 1
	}
	defer pg.Stop()
	serverURL = fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres", port)
	if err := prepareTemplate(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "template:", err)
		return 1
	}
	return m.Run()
}

func dbURL(name string) string { return serverURL[:len(serverURL)-len("/postgres")] + "/" + name }

func prepareTemplate(ctx context.Context) error {
	admin, err := pgxpool.New(ctx, serverURL)
	if err != nil {
		return err
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+templateDB); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dbURL(templateDB))
	if err != nil {
		return err
	}
	defer pool.Close()
	_, err = postgres.MigratePool(ctx, pool, postgres.DefaultAppRole)
	return err
}

// newPGStore returns a store on a fresh migrated database.
func newPGStore(t *testing.T) store.Store {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("t%d_%d", dbSeq.Add(1), time.Now().UnixNano()%1000)
	admin, err := pgxpool.New(ctx, serverURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name+` TEMPLATE `+templateDB); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dbURL(name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return postgres.New(pool, nil)
}
