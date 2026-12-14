package postgres

// Tests run against one embedded Postgres 16 per package run (no Docker on dev boxes, design
// section 20). The schema is migrated once into a template database; every test clones it, so
// tests never share rows. The first run downloads the Postgres binary into
// ~/.embedded-postgres-go, the library's default cache.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/jcs"
	"github.com/lattiq/consent/backend/internal/store"
)

const templateDB = "clm_template"

var (
	serverURL string // ".../postgres"; databases are created from here
	dbSeq     atomic.Int64
)

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	port, err := freePort()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	runtime, err := os.MkdirTemp("", "clm-pg-")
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
	// Binaries are extracted once into the library's default cache directory and reused; the
	// runtime and data directories are per run so concurrent runs do not collide.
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
	_, err = MigratePool(ctx, pool, DefaultAppRole)
	return err
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func dbURL(name string) string {
	return serverURL[:len(serverURL)-len("/postgres")] + "/" + name
}

// createDB makes a fresh database, from the migrated template unless blank is set.
func createDB(t *testing.T, blank bool) string {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("t%d_%d", dbSeq.Add(1), time.Now().UnixNano()%1000)
	admin, err := pgxpool.New(ctx, serverURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	sql := `CREATE DATABASE ` + name
	if !blank {
		sql += ` TEMPLATE ` + templateDB
	}
	if _, err := admin.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	return name
}

// newPool connects to name as the superuser and closes at test end.
func newPool(t *testing.T, name string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dbURL(name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// newStore returns a store on a fresh migrated database.
func newStore(t *testing.T) *Postgres {
	t.Helper()
	return New(newPool(t, createDB(t, false)), nil)
}

// newUUID is a UUIDv7: 48-bit millisecond timestamp, version and variant bits, random tail.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	ms := uint64(time.Now().UnixMilli())
	b[0], b[1], b[2], b[3], b[4], b[5] = byte(ms>>40), byte(ms>>32), byte(ms>>24), byte(ms>>16), byte(ms>>8), byte(ms)
	b[6] = 0x70 | b[6]&0x0f
	b[8] = 0x80 | b[8]&0x3f
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// hashEvent is sha256(JCS(doc)) as the engine computes it.
func hashEvent(t *testing.T, ev consent.Event) consent.Hash {
	t.Helper()
	canon, err := jcs.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canon)
	return consent.Hash("sha256:" + hex.EncodeToString(sum[:]))
}

// writeSet builds a chained write set of one event on the locked principal, as the engine would.
func writeSet(t *testing.T, p *consent.Principal, ev consent.Event, upserts ...consent.Consent) *store.WriteSet {
	t.Helper()
	ev.Principal, ev.N, ev.Prev = p.ID, p.N+1, p.Head
	if ev.At.IsZero() {
		ev.At = time.Now().Truncate(time.Microsecond)
	}
	if ev.ID == "" {
		ev.ID = newUUID()
	}
	if ev.ConfigVersion == 0 {
		ev.ConfigVersion = 1
	}
	if ev.System == "" {
		ev.System = "test"
	}
	h := hashEvent(t, ev)
	for i := range upserts {
		if upserts[i].EventID == "" {
			upserts[i].EventID = ev.ID
		}
	}
	return &store.WriteSet{Events: []consent.Event{ev}, Upserts: upserts,
		Principal: consent.Principal{ID: p.ID, N: p.N + 1, Head: &h, ChildOrWard: p.ChildOrWard, Lang: p.Lang}}
}

// appendEvent appends one event of typ on principal, with an optional projection row, and returns it.
func appendEvent(t *testing.T, s *Postgres, principal string, ev consent.Event, upserts ...consent.Consent) consent.Event {
	t.Helper()
	var out consent.Event
	err := s.Append(context.Background(), principal, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := writeSet(t, p, ev, upserts...)
		out = ws.Events[0]
		return ws, nil
	})
	if err != nil {
		t.Fatalf("append %s on %q: %v", ev.Type, principal, err)
	}
	return out
}

// given is a projection row for an accepted consent.
func given(principal string, purpose consent.ID, eventID string, at time.Time, validity time.Duration) consent.Consent {
	c := consent.Consent{Principal: principal, Purpose: purpose, Base: consent.BaseGiven, PurposeVersion: 1, EventID: eventID,
		At: at, Since: at, Channel: "web"}
	if validity > 0 {
		c.ExpiresAt = at.Add(validity)
	}
	return c
}

// sameJSON compares parsed JSON: the response column is jsonb, so replayed bytes are normalised.
func sameJSON(t *testing.T, got []byte, want string) bool {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("stored body %q: %v", got, err)
	}
	must(t, json.Unmarshal([]byte(want), &b))
	return reflect.DeepEqual(a, b)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
