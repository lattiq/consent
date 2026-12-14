package obs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// PGXTracer is a pgx.QueryTracer that records one span per query. It records the statement text,
// never the arguments, which can hold principal ids.
type PGXTracer struct{}

var _ pgx.QueryTracer = PGXTracer{}

type spanKey struct{}

// TraceQueryStart implements pgx.QueryTracer.
func (PGXTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx // not inside a traced request or job: do not start orphan traces
	}
	ctx, span := Start(ctx, "db.query", attribute.String("db.system.name", "postgresql"), attribute.String("db.query.text", data.SQL))
	return context.WithValue(ctx, spanKey{}, span)
}

// TraceQueryEnd implements pgx.QueryTracer.
func (PGXTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if span, ok := ctx.Value(spanKey{}).(trace.Span); ok {
		End(span, data.Err)
	}
}
