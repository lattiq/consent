package obs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recordSpans installs a recording tracer provider for the test and returns the recorder.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return sr
}

func TestStartEndRecordsFailure(t *testing.T) {
	sr := recordSpans(t)
	_, ok := Start(context.Background(), "engine.Check")
	End(ok, nil)
	_, bad := Start(context.Background(), "engine.Capture")
	End(bad, errors.New("boom"))
	_, gone := Start(context.Background(), "engine.Feed")
	End(gone, context.Canceled)
	spans := sr.Ended()
	if len(spans) != 3 {
		t.Fatalf("%d spans", len(spans))
	}
	for i, wantErr := range []bool{false, true, false} {
		if got := spans[i].Status().Code.String() == "Error"; got != wantErr {
			t.Errorf("%s: error status = %v, want %v", spans[i].Name(), got, wantErr)
		}
	}
}

func TestPGXTracerSpansOnlyInsideATrace(t *testing.T) {
	sr := recordSpans(t)
	tel := newTestTelemetry(t)
	tr, err := NewPGXTracer(tel.MeterProvider(), "primary")
	if err != nil {
		t.Fatal(err)
	}
	ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
	if n := len(sr.Ended()); n != 0 {
		t.Fatalf("%d spans outside a trace, want none", n)
	}
	parent, root := Start(context.Background(), "api")
	ctx = tr.TraceQueryStart(parent, nil, pgx.TraceQueryStartData{SQL: "SELECT state FROM consents WHERE principal_id = $1", Args: []any{"SECRET-PERSON"}})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: &pgconn.PgError{Code: "40001"}})
	root.End()
	spans := sr.Ended()
	if len(spans) != 2 || spans[0].Name() != "SELECT consents" || spans[0].Status().Code.String() != "Error" || spans[0].SpanKind().String() != "client" {
		t.Fatalf("spans = %v", spans)
	}
	got := map[string]string{}
	for _, a := range spans[0].Attributes() {
		got[string(a.Key)] = a.Value.String()
		if strings.Contains(a.Value.String(), "SECRET-PERSON") {
			t.Errorf("query argument recorded in %s", a.Key)
		}
	}
	for k, v := range map[string]string{"db.system.name": "postgresql", "db.operation.name": "SELECT", "db.collection.name": "consents",
		"db.response.status_code": "40001", "error.type": "40001"} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	body := scrape(t, tel)
	for _, want := range []string{
		`db_client_operation_duration_seconds_count{db_collection_name="consents",db_operation_name="SELECT",db_response_status_code="40001",db_system_name="postgresql",error_type="40001"} 1`,
		`db_client_operation_duration_seconds_count{db_operation_name="SELECT",db_system_name="postgresql"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, "SECRET-PERSON") {
		t.Error("metrics hold a query argument")
	}
}

func TestPGXTracerBatchAndAcquire(t *testing.T) {
	sr := recordSpans(t)
	tel := newTestTelemetry(t)
	tr, _ := NewPGXTracer(tel.MeterProvider(), "replica")
	parent, root := Start(context.Background(), "api")
	b := &pgx.Batch{}
	b.Queue("INSERT INTO events VALUES ($1)", "SECRET-PERSON")
	b.Queue("UPDATE consents SET x = 1")
	ctx := tr.TraceBatchStart(parent, nil, pgx.TraceBatchStartData{Batch: b})
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "UPDATE consents SET x = 1", Err: errors.New("boom")})
	tr.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
	root.End()
	if spans := sr.Ended(); len(spans) != 2 || spans[0].Name() != "BATCH" || spans[0].Status().Code.String() != "Error" {
		t.Fatalf("spans = %v", spans)
	}
	actx := tr.TraceAcquireStart(context.Background(), nil, pgxpool.TraceAcquireStartData{})
	tr.TraceAcquireEnd(actx, nil, pgxpool.TraceAcquireEndData{})
	if body := scrape(t, tel); !strings.Contains(body, `db_client_connection_wait_time_seconds_count{db_client_connection_pool_name="replica"} 1`) {
		t.Errorf("no acquire wait recorded:\n%s", body)
	}
}

func TestSummarize(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]string{
		"SELECT 1":                                       "SELECT",
		"select a from principals where id = $1":         "SELECT principals",
		"SELECT extract(epoch FROM at) FROM feed":        "SELECT feed",
		"SELECT x FROM unnest($1::text[]) AS u(x)":       "SELECT",
		"INSERT INTO events (id) VALUES ($1)":            "INSERT events",
		"  -- note\n UPDATE consents SET a = 'FROM x'":   "UPDATE consents",
		"DELETE FROM idempotency WHERE at < $1":          "DELETE idempotency",
		"WITH q AS (SELECT 1 FROM unsequenced) SELECT 1": "WITH",
		"/* c */ LISTEN \"config\"":                      "LISTEN",
		"":                                               "postgresql",
	} {
		if got := summarize(sql).name; got != want {
			t.Errorf("summarize(%q) = %q, want %q", sql, got, want)
		}
	}
}
