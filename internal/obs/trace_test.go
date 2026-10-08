package obs

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestSetupTracingOffByDefault(t *testing.T) {
	before := otel.GetTracerProvider()
	shutdown, err := SetupTracing(context.Background(), TraceOptions{})
	if err != nil || shutdown(context.Background()) != nil {
		t.Fatalf("off: %v", err)
	}
	if otel.GetTracerProvider() != before {
		t.Error("tracing is off but a tracer provider was installed")
	}
}

func TestSetupTracingRejectsBadRatio(t *testing.T) {
	t.Parallel()
	for _, r := range []float64{-0.1, 1.5} {
		if _, err := SetupTracing(context.Background(), TraceOptions{Endpoint: "http://localhost:4318", SampleRatio: r}); err == nil {
			t.Errorf("ratio %v accepted", r)
		}
	}
}

func TestStartEndRecordsFailure(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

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
	sr := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	var tr PGXTracer
	ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
	if n := len(sr.Ended()); n != 0 {
		t.Fatalf("%d spans outside a trace, want none", n)
	}
	parent, root := Start(context.Background(), "api")
	ctx = tr.TraceQueryStart(parent, nil, pgx.TraceQueryStartData{SQL: "SELECT $1", Args: []any{"SECRET-PERSON"}})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: errors.New("boom")})
	root.End()
	spans := sr.Ended()
	if len(spans) != 2 || spans[0].Name() != "db.query" || spans[0].Status().Code.String() != "Error" {
		t.Fatalf("spans = %v", spans)
	}
	for _, a := range spans[0].Attributes() {
		if a.Value.String() == "SECRET-PERSON" {
			t.Error("query argument recorded")
		}
	}
}

func TestFirstExportErrorLogsOnce(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	handle := firstExportError(slog.New(slog.NewJSONHandler(&buf, nil)))
	handle(errors.New("dial tcp: connection refused"))
	handle(errors.New("second"))
	handle(errors.New("third"))
	out := buf.String()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, "connection refused") {
		t.Errorf("want one Warn line with the first error, got:\n%s", out)
	}
}
