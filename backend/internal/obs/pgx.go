package obs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// DBDurationBuckets are the bucket bounds the database semantic conventions advise for
// db.client.operation.duration and db.client.connection.wait_time, in seconds.
var DBDurationBuckets = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}

// PGXTracer instruments one Postgres pool following the database semantic conventions: a span
// per query or batch inside a traced request or job, named by operation and table such as
// "SELECT consents"; the db.client.operation.duration histogram for every query; and the
// db.client.connection.wait_time histogram for every acquire. It records the statement text,
// never the arguments, which can hold principal ids.
type PGXTracer struct {
	pool     metric.MeasurementOption
	duration metric.Float64Histogram
	wait     metric.Float64Histogram

	summaries sync.Map // SQL text -> querySummary
	cached    atomic.Int32
}

var (
	_ pgx.QueryTracer       = (*PGXTracer)(nil)
	_ pgx.BatchTracer       = (*PGXTracer)(nil)
	_ pgxpool.AcquireTracer = (*PGXTracer)(nil)
)

// maxSummaries bounds the cache of parsed statements. Statements are constants in the code, so
// the bound is never reached in practice; past it statements are parsed on every call.
const maxSummaries = 1024

// NewPGXTracer creates the instruments for the pool named pool ("primary" or "replica") on mp.
// A nil mp records spans only.
func NewPGXTracer(mp metric.MeterProvider, pool string) (*PGXTracer, error) {
	if mp == nil {
		mp = noop.NewMeterProvider()
	}
	m := mp.Meter(scopeName)
	duration, err := m.Float64Histogram("db.client.operation.duration", metric.WithUnit("s"),
		metric.WithDescription("Duration of database client operations."), metric.WithExplicitBucketBoundaries(DBDurationBuckets...))
	if err != nil {
		return nil, err
	}
	wait, err := m.Float64Histogram("db.client.connection.wait_time", metric.WithUnit("s"),
		metric.WithDescription("Time it took to obtain an open connection from the pool."), metric.WithExplicitBucketBoundaries(DBDurationBuckets...))
	if err != nil {
		return nil, err
	}
	return &PGXTracer{pool: metric.WithAttributes(semconv.DBClientConnectionPoolName(pool)), duration: duration, wait: wait}, nil
}

type queryKey struct{}

type acquireKey struct{}

// queryState is what TraceQueryStart hands to TraceQueryEnd.
type queryState struct {
	start   time.Time
	summary querySummary
	span    trace.Span // nil outside a trace
	err     error      // first failed statement of a batch
}

// TraceQueryStart implements pgx.QueryTracer.
func (t *PGXTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return t.begin(ctx, conn, t.summarize(data.SQL), semconv.DBQueryText(data.SQL))
}

// TraceQueryEnd implements pgx.QueryTracer.
func (t *PGXTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	t.end(ctx, data.Err)
}

// TraceBatchStart implements pgx.BatchTracer. A batch is one operation named "BATCH".
func (t *PGXTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	size := 0
	if data.Batch != nil {
		size = data.Batch.Len()
	}
	return t.begin(ctx, conn, querySummary{operation: "BATCH", name: "BATCH"}, semconv.DBOperationBatchSize(size))
}

// TraceBatchQuery implements pgx.BatchTracer. It keeps the first failure for TraceBatchEnd.
func (t *PGXTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if st, ok := ctx.Value(queryKey{}).(*queryState); ok && data.Err != nil && st.err == nil {
		st.err = data.Err
	}
}

// TraceBatchEnd implements pgx.BatchTracer.
func (t *PGXTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	err := data.Err
	if st, ok := ctx.Value(queryKey{}).(*queryState); ok && err == nil {
		err = st.err
	}
	t.end(ctx, err)
}

// TraceAcquireStart implements pgxpool.AcquireTracer.
func (t *PGXTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, acquireKey{}, time.Now())
}

// TraceAcquireEnd implements pgxpool.AcquireTracer.
func (t *PGXTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if start, ok := ctx.Value(acquireKey{}).(time.Time); ok {
		t.wait.Record(ctx, time.Since(start).Seconds(), t.pool)
	}
}

func (t *PGXTracer) begin(ctx context.Context, conn *pgx.Conn, q querySummary, extra attribute.KeyValue) context.Context {
	st := &queryState{start: time.Now(), summary: q}
	if trace.SpanContextFromContext(ctx).IsValid() { // never start orphan traces outside a request or job
		attrs := append(q.attrs(), extra)
		if conn != nil {
			cfg := conn.Config()
			attrs = append(attrs, semconv.DBNamespace(cfg.Database), semconv.ServerAddress(cfg.Host), semconv.ServerPort(int(cfg.Port)))
		}
		ctx, st.span = otel.Tracer(scopeName).Start(ctx, q.name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	}
	return context.WithValue(ctx, queryKey{}, st)
}

func (t *PGXTracer) end(ctx context.Context, err error) {
	st, ok := ctx.Value(queryKey{}).(*queryState)
	if !ok {
		return
	}
	attrs := st.summary.attrs()
	base := len(attrs)
	if err != nil && !isCanceled(err) {
		code := "_OTHER"
		if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
			code = pgErr.Code
			attrs = append(attrs, semconv.DBResponseStatusCode(code))
		}
		attrs = append(attrs, semconv.ErrorTypeKey.String(code))
	}
	t.duration.Record(ctx, time.Since(st.start).Seconds(), metric.WithAttributes(attrs...))
	if st.span != nil {
		st.span.SetAttributes(attrs[base:]...)
		End(st.span, err)
	}
}

func isCanceled(err error) bool { return errors.Is(err, context.Canceled) }

// querySummary is the low-cardinality description of one statement.
type querySummary struct {
	operation, collection, name string
}

func (q querySummary) attrs() []attribute.KeyValue {
	a := []attribute.KeyValue{semconv.DBSystemNamePostgreSQL}
	if q.operation != "" {
		a = append(a, semconv.DBOperationName(q.operation))
	}
	if q.collection != "" {
		a = append(a, semconv.DBCollectionName(q.collection))
	}
	return a
}

func (t *PGXTracer) summarize(sql string) querySummary {
	if q, ok := t.summaries.Load(sql); ok {
		return q.(querySummary)
	}
	q := summarize(sql)
	if t.cached.Load() < maxSummaries {
		if _, loaded := t.summaries.LoadOrStore(sql, q); !loaded {
			t.cached.Add(1)
		}
	}
	return q
}

// summarize finds the operation (the first keyword) and, for a plain INSERT, UPDATE, DELETE,
// SELECT or COPY, the first table it names. Anything it cannot read simply has no table.
func summarize(sql string) querySummary {
	toks := tokens(sql, 64)
	if len(toks) == 0 {
		return querySummary{name: "postgresql"}
	}
	q := querySummary{operation: strings.ToUpper(toks[0])}
	after := func(word string) string {
		depth := 0
		for i, tok := range toks {
			switch {
			case tok == "(":
				depth++
			case tok == ")":
				depth--
			case depth == 0 && strings.EqualFold(tok, word) && i+1 < len(toks) && isIdent(toks[i+1]):
				if word == "FROM" && i+2 < len(toks) && toks[i+2] == "(" {
					return "" // a function such as unnest(...), not a table
				}
				return toks[i+1]
			}
		}
		return ""
	}
	switch q.operation {
	case "INSERT":
		q.collection = after("INTO")
	case "DELETE", "SELECT":
		q.collection = after("FROM")
	case "UPDATE", "COPY":
		if len(toks) > 1 && isIdent(toks[1]) {
			q.collection = toks[1]
		}
	}
	q.name = q.operation
	if q.collection != "" {
		q.name += " " + q.collection
	}
	return q
}

// tokens splits sql into words and parentheses, skipping comments, literals and punctuation, and
// stops after limit tokens.
func tokens(sql string, limit int) []string {
	var out []string
	for i := 0; i < len(sql) && len(out) < limit; {
		c := sql[i]
		switch {
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			if j := strings.IndexByte(sql[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(sql)
			}
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			if j := strings.Index(sql[i:], "*/"); j >= 0 {
				i += j + 2
			} else {
				i = len(sql)
			}
		case c == '\'':
			j := strings.IndexByte(sql[i+1:], '\'')
			if j < 0 {
				return out
			}
			i += j + 2
		case c == '(' || c == ')':
			out = append(out, string(c))
			i++
		case isWordByte(c):
			j := i
			for j < len(sql) && isWordByte(sql[j]) {
				j++
			}
			out = append(out, sql[i:j])
			i = j
		default:
			i++
		}
	}
	return out
}

func isWordByte(c byte) bool {
	return c == '_' || c == '.' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// isIdent reports whether tok can be a table name: it starts with a letter or underscore.
func isIdent(tok string) bool {
	if tok == "" {
		return false
	}
	c := tok[0]
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
