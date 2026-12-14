package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "github.com/lattiq/consent/backend"

// TraceOptions configure SetupTracing.
type TraceOptions struct {
	// Endpoint is the OTLP/HTTP collector URL, such as http://localhost:4318. Empty turns
	// tracing off: no exporter is built and every span is a no-op.
	Endpoint string
	// SampleRatio is the fraction of new traces recorded, 0 to 1. A parent's decision wins.
	SampleRatio float64
	Service     string
	Version     string
	Environment string
	// Log receives the first exporter error, at Warn. Nil uses slog.Default.
	Log *slog.Logger
}

// SetupTracing installs the global tracer provider and W3C trace context propagation and returns
// the function that flushes and stops the exporter. With no endpoint it does nothing and the
// returned function is a no-op. Spans never gate a request or the audit chain: an exporter
// that fails drops spans.
func SetupTracing(ctx context.Context, o TraceOptions) (shutdown func(context.Context) error, err error) {
	noop := func(context.Context) error { return nil }
	if o.Endpoint == "" {
		return noop, nil
	}
	if o.SampleRatio < 0 || o.SampleRatio > 1 {
		return noop, fmt.Errorf("trace sample ratio %v is not between 0 and 1", o.SampleRatio)
	}
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(o.Endpoint))
	if err != nil {
		return noop, fmt.Errorf("otlp exporter: %w", err)
	}
	attrs := []attribute.KeyValue{attribute.String("service.name", o.Service), attribute.String("service.version", o.Version)}
	if o.Environment != "" {
		attrs = append(attrs, attribute.String("deployment.environment.name", o.Environment))
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(5*time.Second)),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(o.SampleRatio))),
		sdktrace.WithResource(resource.NewSchemaless(attrs...)),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	otel.SetErrorHandler(otel.ErrorHandlerFunc(firstExportError(o.Log)))
	return tp.Shutdown, nil
}

// firstExportError returns an error handler that logs the first error at Warn, so a wrong
// endpoint shows up once, and drops the rest instead of printing one line per batch.
func firstExportError(log *slog.Logger) func(error) {
	if log == nil {
		log = slog.Default()
	}
	var once sync.Once
	return func(err error) {
		once.Do(func() { log.Warn("obs trace export errored; further export errors are not logged", "error", err) })
	}
}

// Start begins a span named after the operation, such as "engine.Check". With tracing off it
// returns a no-op span.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return otel.Tracer(tracerName).Start(ctx, name, trace.WithAttributes(attrs...))
}

// End finishes span and marks it failed when err is a real failure. A cancelled context is the
// caller going away, not a fault.
func End(span trace.Span, err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}
