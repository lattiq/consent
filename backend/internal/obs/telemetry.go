package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Protocols an OTLP exporter can speak. http/protobuf is the OpenTelemetry default.
const (
	ProtocolHTTP = "http/protobuf"
	ProtocolGRPC = "grpc"
)

// ExportErrorEvery is the shortest gap between two logged exporter errors. The errors in
// between are counted and the count goes on the next line, so a collector that is down shows
// up once a minute instead of once per batch.
const ExportErrorEvery = time.Minute

// Options configure Setup.
type Options struct {
	// Resource names the process; build it with NewResource.
	Resource *resource.Resource
	// OTLPEndpoint is the collector's base URL, such as http://localhost:4318. It turns on
	// trace and metric export and wins over OTEL_EXPORTER_OTLP_ENDPOINT. Over http/protobuf
	// the signal paths /v1/traces and /v1/metrics are appended.
	OTLPEndpoint string
	// SampleRatio is the fraction of new traces recorded, 0 to 1. A parent's decision wins.
	// When SampleRatioSet is false and OTEL_TRACES_SAMPLER is set, the SDK's sampler from
	// the environment is used instead.
	SampleRatio    float64
	SampleRatioSet bool
	// Log receives exporter errors, at most one line per ExportErrorEvery. Nil uses slog.Default.
	Log *slog.Logger
	// Getenv reads the environment; nil uses os.Getenv. Tests replace it.
	Getenv func(string) string
}

// Telemetry is the process's OpenTelemetry setup: a meter provider that always feeds the
// Prometheus scrape handler, and trace and metric export over OTLP when configured.
type Telemetry struct {
	meter       *sdkmetric.MeterProvider
	tracer      *sdktrace.TracerProvider // nil when tracing is off
	scrape      http.Handler
	metricsPush bool
	tracesProto string
	metricProto string
}

// Setup builds the providers. Tracing installs the global tracer provider and W3C trace
// context and baggage propagation; with tracing off the global provider stays a no-op and no
// span is recorded. Metrics are always collected for the admin /metrics endpoint, and pushed
// over OTLP as well when an endpoint is set. OTEL_SDK_DISABLED=true turns off every OTLP
// export; the scrape endpoint keeps working because alerts depend on it. Telemetry never gates
// a request or the audit chain: an exporter that fails drops data.
func Setup(ctx context.Context, o Options) (*Telemetry, error) {
	getenv := o.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if o.Resource == nil {
		return nil, errors.New("telemetry: no resource")
	}
	if o.SampleRatio < 0 || o.SampleRatio > 1 {
		return nil, fmt.Errorf("trace sample ratio %v is not between 0 and 1", o.SampleRatio)
	}
	traces, err := exportConfig(getenv, "TRACES", o.OTLPEndpoint)
	if err != nil {
		return nil, err
	}
	metrics, err := exportConfig(getenv, "METRICS", o.OTLPEndpoint)
	if err != nil {
		return nil, err
	}
	otel.SetErrorHandler(newExportErrors(o.Log, ExportErrorEvery, time.Now))

	t := &Telemetry{}
	if traces.enabled {
		exp, err := traceExporter(ctx, traces)
		if err != nil {
			return nil, err
		}
		opts := []sdktrace.TracerProviderOption{sdktrace.WithBatcher(exp), sdktrace.WithResource(o.Resource)}
		if o.SampleRatioSet || getenv("OTEL_TRACES_SAMPLER") == "" {
			opts = append(opts, sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(o.SampleRatio))))
		}
		t.tracer, t.tracesProto = sdktrace.NewTracerProvider(opts...), traces.protocol
	}

	reg := prometheus.NewRegistry()
	prom, err := otelprom.New(otelprom.WithRegisterer(reg), otelprom.WithoutScopeInfo())
	if err != nil {
		return nil, t.fail(ctx, fmt.Errorf("prometheus exporter: %w", err))
	}
	mopts := []sdkmetric.Option{sdkmetric.WithResource(o.Resource), sdkmetric.WithReader(prom)}
	if metrics.enabled {
		exp, err := metricExporter(ctx, metrics)
		if err != nil {
			return nil, t.fail(ctx, err)
		}
		mopts = append(mopts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)))
		t.metricsPush, t.metricProto = true, metrics.protocol
	}
	t.meter = sdkmetric.NewMeterProvider(mopts...)
	t.scrape = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	if err := runtime.Start(runtime.WithMeterProvider(t.meter)); err != nil {
		return nil, t.fail(ctx, fmt.Errorf("runtime metrics: %w", err))
	}

	if t.tracer != nil {
		otel.SetTracerProvider(t.tracer)
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	}
	return t, nil
}

// fail stops whatever Setup built before err and returns err.
func (t *Telemetry) fail(ctx context.Context, err error) error {
	_ = t.Shutdown(ctx)
	return err
}

// MeterProvider is where every instrument is created.
func (t *Telemetry) MeterProvider() metric.MeterProvider { return t.meter }

// MetricsHandler serves the Prometheus text exposition of every instrument. Mount it on the
// private admin listener only: labels name systems and reveal volumes.
func (t *Telemetry) MetricsHandler() http.Handler { return t.scrape }

// Tracing reports whether spans are exported, and over which protocol.
func (t *Telemetry) Tracing() (bool, string) { return t.tracer != nil, t.tracesProto }

// MetricsPush reports whether metrics are pushed over OTLP, and over which protocol.
func (t *Telemetry) MetricsPush() (bool, string) { return t.metricsPush, t.metricProto }

// Shutdown flushes and stops the tracer and meter providers within ctx. It is safe to call
// on a partly built Telemetry and more than once.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	var errs []error
	if t.tracer != nil {
		errs = append(errs, t.tracer.Shutdown(ctx))
	}
	if t.meter != nil {
		if err := t.meter.Shutdown(ctx); err != nil && !errors.Is(err, sdkmetric.ErrReaderShutdown) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// signalExport is how one signal leaves the process.
type signalExport struct {
	enabled  bool
	protocol string
	url      string // from Options.OTLPEndpoint; empty lets the exporter read OTEL_EXPORTER_OTLP_*
}

// exportConfig decides whether signal ("TRACES" or "METRICS") is exported over OTLP. It is on
// when an endpoint is given by flag or environment, or OTEL_<SIGNAL>_EXPORTER names otlp, and
// off when OTEL_SDK_DISABLED is true or OTEL_<SIGNAL>_EXPORTER names only other exporters.
func exportConfig(getenv func(string) string, signal, flagEndpoint string) (signalExport, error) {
	if disabled, _ := strconv.ParseBool(getenv("OTEL_SDK_DISABLED")); disabled {
		return signalExport{}, nil
	}
	allowed := map[string][]string{"TRACES": {"otlp", "none"}, "METRICS": {"otlp", "prometheus", "none"}}[signal]
	var named []string
	for e := range strings.SplitSeq(getenv("OTEL_"+signal+"_EXPORTER"), ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); e == "" {
			continue
		}
		if !slices.Contains(allowed, e) {
			return signalExport{}, fmt.Errorf("OTEL_%s_EXPORTER=%q is not supported (want one of %s)", signal, e, strings.Join(allowed, ", "))
		}
		named = append(named, e)
	}
	wantOTLP := slices.Contains(named, "otlp")
	if len(named) > 0 && !wantOTLP {
		return signalExport{}, nil
	}
	endpoint := flagEndpoint != "" || getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") != "" || getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != ""
	if !endpoint && !wantOTLP {
		return signalExport{}, nil
	}
	proto := cmpOr(getenv("OTEL_EXPORTER_OTLP_"+signal+"_PROTOCOL"), getenv("OTEL_EXPORTER_OTLP_PROTOCOL"), ProtocolHTTP)
	if proto != ProtocolHTTP && proto != ProtocolGRPC {
		return signalExport{}, fmt.Errorf("OTLP protocol %q is not supported for %s (want %s or %s)", proto, strings.ToLower(signal), ProtocolHTTP, ProtocolGRPC)
	}
	s := signalExport{enabled: true, protocol: proto}
	if flagEndpoint != "" {
		u, err := url.Parse(flagEndpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return signalExport{}, fmt.Errorf("OTLP endpoint %q is not an http or https URL", flagEndpoint)
		}
		s.url = flagEndpoint
		if proto == ProtocolHTTP {
			s.url = strings.TrimRight(flagEndpoint, "/") + "/v1/" + strings.ToLower(signal)
		}
	}
	return s, nil
}

func cmpOr(vals ...string) string {
	for _, v := range vals {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			return v
		}
	}
	return ""
}

func traceExporter(ctx context.Context, s signalExport) (sdktrace.SpanExporter, error) {
	var (
		exp sdktrace.SpanExporter
		err error
	)
	switch s.protocol {
	case ProtocolGRPC:
		var opts []otlptracegrpc.Option
		if s.url != "" {
			opts = append(opts, otlptracegrpc.WithEndpointURL(s.url))
		}
		exp, err = otlptracegrpc.New(ctx, opts...)
	default:
		var opts []otlptracehttp.Option
		if s.url != "" {
			opts = append(opts, otlptracehttp.WithEndpointURL(s.url))
		}
		exp, err = otlptracehttp.New(ctx, opts...)
	}
	if err != nil {
		return nil, fmt.Errorf("otlp trace exporter: %w", err)
	}
	return exp, nil
}

func metricExporter(ctx context.Context, s signalExport) (sdkmetric.Exporter, error) {
	var (
		exp sdkmetric.Exporter
		err error
	)
	switch s.protocol {
	case ProtocolGRPC:
		var opts []otlpmetricgrpc.Option
		if s.url != "" {
			opts = append(opts, otlpmetricgrpc.WithEndpointURL(s.url))
		}
		exp, err = otlpmetricgrpc.New(ctx, opts...)
	default:
		var opts []otlpmetrichttp.Option
		if s.url != "" {
			opts = append(opts, otlpmetrichttp.WithEndpointURL(s.url))
		}
		exp, err = otlpmetrichttp.New(ctx, opts...)
	}
	if err != nil {
		return nil, fmt.Errorf("otlp metric exporter: %w", err)
	}
	return exp, nil
}

// exportErrors logs OpenTelemetry errors at Warn, at most once per every, with the number of
// errors dropped since the last line.
type exportErrors struct {
	log   *slog.Logger
	every time.Duration
	now   func() time.Time

	mu      sync.Mutex
	last    time.Time
	dropped int
}

func newExportErrors(log *slog.Logger, every time.Duration, now func() time.Time) *exportErrors {
	if log == nil {
		log = slog.Default()
	}
	return &exportErrors{log: log, every: every, now: now}
}

// Handle implements otel.ErrorHandler.
func (e *exportErrors) Handle(err error) {
	e.mu.Lock()
	now := e.now()
	if !e.last.IsZero() && now.Sub(e.last) < e.every {
		e.dropped++
		e.mu.Unlock()
		return
	}
	dropped := e.dropped
	e.last, e.dropped = now, 0
	e.mu.Unlock()
	e.log.WarnContext(context.Background(), "obs.Telemetry export errored", "error", err, "suppressed", dropped, "quiet_for", e.every)
}
