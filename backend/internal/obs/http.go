package obs

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// OperationKey names the OpenAPI operation a request was routed to, such as "check". It is the
// one attribute on HTTP spans outside the semantic conventions.
const OperationKey = attribute.Key("consent.operation")

// HTTPDurationBuckets are the bucket bounds the HTTP semantic conventions advise for
// http.server.request.duration, in seconds.
var HTTPDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

// HTTPServer records the server span and the http.server.* metrics of each request, following
// the OpenTelemetry HTTP semantic conventions. It records the route template, never the URL:
// paths hold principal ids. A nil *HTTPServer records spans only.
type HTTPServer struct {
	duration metric.Float64Histogram
	active   metric.Int64UpDownCounter
}

// NewHTTPServer creates the instruments on mp.
func NewHTTPServer(mp metric.MeterProvider) (*HTTPServer, error) {
	m := mp.Meter(scopeName)
	duration, err := m.Float64Histogram("http.server.request.duration", metric.WithUnit("s"),
		metric.WithDescription("Duration of HTTP server requests."), metric.WithExplicitBucketBoundaries(HTTPDurationBuckets...))
	if err != nil {
		return nil, err
	}
	active, err := m.Int64UpDownCounter("http.server.active_requests", metric.WithUnit("{request}"),
		metric.WithDescription("Number of active HTTP server requests."))
	if err != nil {
		return nil, err
	}
	return &HTTPServer{duration: duration, active: active}, nil
}

// ServerRequest is one request in flight; End it once.
type ServerRequest struct {
	h      *HTTPServer
	span   trace.Span
	start  time.Time
	common []attribute.KeyValue // method, scheme, route, protocol version
	active metric.MeasurementOption
}

// Begin starts the server span of r, continuing the trace in its W3C traceparent header if it
// has one, and counts the request as active. route is the matched pattern's path template, such
// as "/v1/principals/{principal}", or "" when no route matched. operation is the OpenAPI
// operation id. The span is named "{method} {route}".
func (h *HTTPServer) Begin(r *http.Request, route, operation string) (context.Context, *ServerRequest) {
	method, original := normalizeMethod(r.Method)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	common := []attribute.KeyValue{semconv.HTTPRequestMethodKey.String(method), semconv.URLScheme(scheme),
		semconv.NetworkProtocolVersion(protocolVersion(r))}
	if route != "" {
		common = append(common, semconv.HTTPRoute(route))
	}
	attrs := append([]attribute.KeyValue{}, common...)
	if original != "" {
		attrs = append(attrs, semconv.HTTPRequestMethodOriginal(original))
	}
	if host, port := splitHost(r.Host); host != "" {
		attrs = append(attrs, semconv.ServerAddress(host))
		if port > 0 {
			attrs = append(attrs, semconv.ServerPort(port))
		}
	}
	if operation != "" {
		attrs = append(attrs, OperationKey.String(operation))
	}
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := otel.Tracer(scopeName).Start(ctx, spanName(method, route),
		trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(attrs...))
	sr := &ServerRequest{h: h, span: span, start: time.Now(), common: common}
	if h != nil {
		sr.active = metric.WithAttributes(semconv.HTTPRequestMethodKey.String(method), semconv.URLScheme(scheme))
		h.active.Add(ctx, 1, sr.active)
	}
	return ctx, sr
}

// End records the response status on the span and the duration metric and ends the span. A
// 5xx sets error.type to the status code and marks the span failed.
func (s *ServerRequest) End(ctx context.Context, status int) {
	attrs := append(slices.Clip(s.common), semconv.HTTPResponseStatusCode(status))
	if status >= 500 {
		attrs = append(attrs, semconv.ErrorTypeKey.String(strconv.Itoa(status)))
		s.span.SetStatus(codes.Error, "")
	}
	s.span.SetAttributes(attrs[len(s.common):]...)
	s.span.End()
	if s.h != nil {
		s.h.duration.Record(ctx, time.Since(s.start).Seconds(), metric.WithAttributes(attrs...))
		s.h.active.Add(ctx, -1, s.active)
	}
}

func spanName(method, route string) string {
	if method == "_OTHER" {
		method = "HTTP"
	}
	if route == "" {
		return method
	}
	return method + " " + route
}

// normalizeMethod maps a method to the set the conventions know, so a client cannot create
// metric series with made-up methods. Others become "_OTHER" with the original returned.
func normalizeMethod(m string) (method, original string) {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return m, ""
	}
	return "_OTHER", m
}

func protocolVersion(r *http.Request) string {
	if r.ProtoMajor >= 2 && r.ProtoMinor == 0 {
		return strconv.Itoa(r.ProtoMajor)
	}
	return strconv.Itoa(r.ProtoMajor) + "." + strconv.Itoa(r.ProtoMinor)
}

func splitHost(hostport string) (string, int) {
	if hostport == "" {
		return "", 0
	}
	host, p, err := net.SplitHostPort(hostport)
	if err != nil {
		return hostport, 0
	}
	port, _ := strconv.Atoi(p)
	return host, port
}
