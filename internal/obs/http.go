package obs

import (
	"context"
	"net/http"
	"strconv"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// StartRequest begins the server span of one API request, continuing the trace in the request's
// W3C traceparent header if it has one. The span carries the method and the route name, never
// the URL: paths hold principal ids. With tracing off it returns a no-op span.
func StartRequest(ctx context.Context, h http.Header, method, route string) (context.Context, trace.Span) {
	ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(h))
	return otel.Tracer(tracerName).Start(ctx, "api."+route, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("http.request.method", method), attribute.String("consent.route", route)))
}

// EndRequest records the response status on span and ends it. A 5xx marks the span failed.
func EndRequest(span trace.Span, status int) {
	span.SetAttributes(attribute.Int("http.response.status_code", status))
	if status >= 500 {
		span.SetStatus(codes.Error, strconv.Itoa(status))
	}
	span.End()
}
