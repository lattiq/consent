package obs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
)

// env returns a Getenv over vars only, so a test never sees the real environment.
func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// newTestTelemetry sets up metrics only, with no export and an empty environment.
func newTestTelemetry(t *testing.T) *Telemetry {
	t.Helper()
	res, err := NewResource(context.Background(), ResourceOptions{Service: "consent", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	tel, err := Setup(context.Background(), Options{Resource: res, SampleRatio: 0.1, Getenv: env(nil),
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })
	return tel
}

// scrape returns the Prometheus exposition of tel.
func scrape(t *testing.T, tel *Telemetry) string {
	t.Helper()
	w := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != 200 {
		t.Fatalf("scrape: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func TestResourceHonoursOTELServiceName(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "consent-eu")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=prod,team=identity")
	res, err := NewResource(context.Background(), ResourceOptions{Service: "consent", Version: "v1.2.3", Environment: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	svc, ver, envName := Identity(res)
	if svc != "consent-eu" || ver != "v1.2.3" || envName != "prod" {
		t.Errorf("identity = %q %q %q", svc, ver, envName)
	}
	if v, ok := res.Set().Value("team"); !ok || v.AsString() != "identity" {
		t.Errorf("OTEL_RESOURCE_ATTRIBUTES not merged: %v", res)
	}
	if v, _ := res.Set().Value("telemetry.sdk.language"); v.AsString() != "go" {
		t.Errorf("SDK attributes missing: %v", res)
	}
}

func TestResourceDefaultsAndBadEnv(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	res, err := NewResource(context.Background(), ResourceOptions{Service: "consent", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if svc, ver, envName := Identity(res); svc != "consent" || ver != "v1" || envName != "" {
		t.Errorf("identity = %q %q %q", svc, ver, envName)
	}
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "no-equals-sign")
	if _, err := NewResource(context.Background(), ResourceOptions{Service: "consent"}); err == nil {
		t.Error("malformed OTEL_RESOURCE_ATTRIBUTES accepted")
	}
}

func TestExportConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		vars   map[string]string
		flag   string
		signal string
		want   signalExport
		err    bool
	}{
		{name: "off by default", signal: "TRACES"},
		{name: "flag over http appends the signal path", signal: "METRICS", flag: "http://collector:4318/",
			want: signalExport{enabled: true, protocol: ProtocolHTTP, url: "http://collector:4318/v1/metrics"}},
		{name: "flag over grpc is used as is", signal: "TRACES", flag: "http://collector:4317",
			vars: map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"},
			want: signalExport{enabled: true, protocol: ProtocolGRPC, url: "http://collector:4317"}},
		{name: "standard endpoint enables, exporter reads it", signal: "TRACES",
			vars: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318"}, want: signalExport{enabled: true, protocol: ProtocolHTTP}},
		{name: "signal endpoint enables only that signal", signal: "METRICS",
			vars: map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://c:4318/v1/traces"}},
		{name: "signal protocol wins", signal: "METRICS",
			vars: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "http/protobuf"},
			want: signalExport{enabled: true, protocol: ProtocolHTTP}},
		{name: "exporter otlp without endpoint uses the default", signal: "TRACES",
			vars: map[string]string{"OTEL_TRACES_EXPORTER": "otlp"}, want: signalExport{enabled: true, protocol: ProtocolHTTP}},
		{name: "exporter none wins over endpoint", signal: "TRACES", flag: "http://c:4318",
			vars: map[string]string{"OTEL_TRACES_EXPORTER": "none"}},
		{name: "prometheus only means no push", signal: "METRICS", flag: "http://c:4318",
			vars: map[string]string{"OTEL_METRICS_EXPORTER": "prometheus"}},
		{name: "sdk disabled", signal: "METRICS", flag: "http://c:4318", vars: map[string]string{"OTEL_SDK_DISABLED": "true"}},
		{name: "unknown exporter", signal: "TRACES", vars: map[string]string{"OTEL_TRACES_EXPORTER": "zipkin"}, err: true},
		{name: "unknown protocol", signal: "TRACES", flag: "http://c", vars: map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/json"}, err: true},
		{name: "bad flag URL", signal: "TRACES", flag: "localhost:4318", err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := exportConfig(env(tc.vars), tc.signal, tc.flag)
			if (err != nil) != tc.err || got != tc.want {
				t.Errorf("got %+v, %v; want %+v, error %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestSetupTracingOffByDefault(t *testing.T) {
	before := otel.GetTracerProvider()
	tel := newTestTelemetry(t)
	if on, _ := tel.Tracing(); on || otel.GetTracerProvider() != before {
		t.Error("tracing is off but a tracer provider was installed")
	}
	if on, _ := tel.MetricsPush(); on {
		t.Error("metrics push on without an endpoint")
	}
}

func TestSetupWithExportShutsDownWithinBudget(t *testing.T) {
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTracerProvider(prevTP); otel.SetTextMapPropagator(prevProp) })
	res, _ := NewResource(context.Background(), ResourceOptions{Service: "consent", Version: "v1"})
	tel, err := Setup(context.Background(), Options{Resource: res, OTLPEndpoint: "http://127.0.0.1:1", SampleRatio: 1,
		Getenv: env(nil), Log: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if on, proto := tel.Tracing(); !on || proto != ProtocolHTTP {
		t.Errorf("tracing = %v %s", on, proto)
	}
	if on, _ := tel.MetricsPush(); !on {
		t.Error("metrics push off")
	}
	_, span := Start(context.Background(), "x")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_ = tel.Shutdown(ctx) // the collector is down: the flush fails, but within the budget
	if took := time.Since(start); took > time.Second {
		t.Errorf("shutdown took %v", took)
	}
}

func TestSetupRejectsBadSettings(t *testing.T) {
	t.Parallel()
	res, _ := NewResource(context.Background(), ResourceOptions{Service: "consent"})
	for _, o := range []Options{
		{Resource: res, SampleRatio: 1.5, Getenv: env(nil)},
		{Resource: res, Getenv: env(map[string]string{"OTEL_METRICS_EXPORTER": "console"})},
		{Getenv: env(nil)},
	} {
		if _, err := Setup(context.Background(), o); err == nil {
			t.Errorf("%+v accepted", o)
		}
	}
}

func TestMetricsEndpointServesRuntimeAndTargetInfo(t *testing.T) {
	body := scrape(t, newTestTelemetry(t))
	for _, want := range []string{"go_goroutine_count", "go_memory_used_bytes", `target_info{`, `service_name="consent"`} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

func TestExportErrorsAreRateLimited(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	now := time.Unix(0, 0)
	h := newExportErrors(slog.New(slog.NewJSONHandler(&buf, nil)), time.Minute, func() time.Time { return now })
	h.Handle(errors.New("dial tcp: connection refused"))
	h.Handle(errors.New("second"))
	h.Handle(errors.New("third"))
	if n := strings.Count(buf.String(), "\n"); n != 1 || !strings.Contains(buf.String(), "connection refused") ||
		!strings.Contains(buf.String(), `"msg":"obs.Telemetry export errored"`) {
		t.Fatalf("want one line with the first error, got:\n%s", buf.String())
	}
	now = now.Add(61 * time.Second)
	h.Handle(errors.New("later"))
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], `"suppressed":2`) || !strings.Contains(lines[1], "later") {
		t.Errorf("after a minute want a second line counting 2 suppressed, got:\n%s", buf.String())
	}
}
