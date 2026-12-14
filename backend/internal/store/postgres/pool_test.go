package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type countingTracer struct{ starts int }

func (c *countingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.starts++
	return ctx
}
func (c *countingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestOpenAppliesPoolOptionsToBothPools(t *testing.T) {
	url := dbURL(createDB(t, false))
	tr := &countingTracer{}
	st, err := Open(context.Background(), Options{URL: url, ReplicaURL: url, MaxConns: 7,
		MaxConnLifetime: 20 * time.Minute, MaxConnIdleTime: 3 * time.Minute, Tracer: func(string) pgx.QueryTracer { return tr }})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := st.(*Postgres)
	stats := p.PoolStats()
	if len(stats) != 2 || stats["primary"].Max != 7 || stats["replica"].Max != 7 {
		t.Errorf("stats = %+v", stats)
	}
	for name, pool := range map[string]*pgxpool.Pool{"primary": p.primary, "replica": p.replica} {
		cfg := pool.Config()
		if cfg.MaxConnLifetime != 20*time.Minute || cfg.MaxConnIdleTime != 3*time.Minute {
			t.Errorf("%s pool: lifetime %v idle %v", name, cfg.MaxConnLifetime, cfg.MaxConnIdleTime)
		}
	}
	if err := p.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if tr.starts == 0 {
		t.Error("tracer saw no query")
	}
}

func TestPoolStatsWithoutReplica(t *testing.T) {
	if got := newStore(t).PoolStats(); len(got) != 1 {
		t.Errorf("stats = %+v, want only the primary", got)
	}
}
