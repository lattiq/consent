package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/store"
)

// Attribute keys of the consent.* instruments. Values are enums and config ids (system ids),
// never principal ids.
const (
	attrCheckValid  = attribute.Key("consent.check.valid")
	attrCheckReason = attribute.Key("consent.check.reason")
	attrEventType   = attribute.Key("consent.event.type")
	attrJob         = attribute.Key("consent.job.name")
	attrSystem      = attribute.Key("consent.system")
)

// jobBuckets bound consent.job.duration, in seconds, up to jobs.JobTimeout.
var jobBuckets = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 300}

// Metrics are the instruments of design section 18, made with the OpenTelemetry metrics API.
// The same values reach the Prometheus scrape on the admin listener and, when configured, the
// OTLP push. Every method is safe on a nil receiver so callers need not check whether metrics
// are enabled.
type Metrics struct {
	http         *obs.HTTPServer
	scrape       http.Handler
	checks       metric.Int64Counter
	events       metric.Int64Counter
	jobDuration  metric.Float64Histogram
	reloadErrors metric.Int64Counter
	leader       atomic.Int64
}

// NewMetrics creates the instruments on tel's meter provider. history and st feed the gauges
// read at collection time: the config version in force, the feed head, lag and unacknowledged
// stops per system, and the connection pools when st has them.
func NewMetrics(tel *obs.Telemetry, history *config.History, st store.Store) (*Metrics, error) {
	mt := tel.MeterProvider().Meter("github.com/lattiq/consent/backend")
	m := &Metrics{scrape: tel.MetricsHandler()}
	var err error
	if m.http, err = obs.NewHTTPServer(tel.MeterProvider()); err != nil {
		return nil, err
	}
	b := builder{m: mt}
	m.checks = b.counter("consent.checks", "{check}", "Check results by validity and reason.")
	m.events = b.counter("consent.events", "{event}", "Events appended through the API, by type.")
	m.reloadErrors = b.counter("consent.config.reload.errors", "{error}", "Failed config reloads on this instance.")
	m.jobDuration = b.histogram("consent.job.duration", "s", "Background job run duration; error.type is set on failed runs.", jobBuckets)
	leader := b.gauge("consent.leader", "{leader}", "1 while this instance holds the job lock, else 0.")
	version := b.gauge("consent.config.version", "{version}", "Config version in force on this instance.")
	head := b.gauge("consent.feed.head", "{event}", "Highest feed sequence number assigned.")
	lag := b.gauge("consent.feed.lag", "{event}", "Feed sequence numbers a system has not yet read.")
	unacked := b.gauge("consent.unacked_stops", "{event}", "Stop events a system has not acknowledged.")
	if b.err != nil {
		return nil, b.err
	}
	m.reloadErrors.Add(context.Background(), 0) // export a zero from the start, so increase() sees the first failure
	state := &feedState{history: history, store: st}
	if _, err := mt.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		o.ObserveInt64(leader, m.leader.Load())
		cur := history.Current()
		if cur == nil {
			return nil
		}
		o.ObserveInt64(version, int64(cur.Number))
		h, systems, ok := state.read(ctx, cur.Bundle.File.SystemIDs())
		if !ok {
			return nil
		}
		o.ObserveInt64(head, h)
		for _, s := range systems {
			sys := metric.WithAttributes(attrSystem.String(string(s.System)))
			o.ObserveInt64(lag, s.Lag, sys)
			o.ObserveInt64(unacked, s.Unacked, sys)
		}
		return nil
	}, leader, version, head, lag, unacked); err != nil {
		return nil, err
	}
	if ps, ok := st.(store.PoolStatter); ok {
		if err := registerPoolMetrics(mt, ps); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// registerPoolMetrics observes the connection pools with the db.client.connection.* names of
// the database semantic conventions. db.client.connection.wait_time comes from the pgx tracer.
func registerPoolMetrics(mt metric.Meter, ps store.PoolStatter) error {
	count, err := mt.Int64ObservableUpDownCounter("db.client.connection.count", metric.WithUnit("{connection}"),
		metric.WithDescription("Connections in the pool by state (idle or used)."))
	if err != nil {
		return err
	}
	maxConns, err := mt.Int64ObservableUpDownCounter("db.client.connection.max", metric.WithUnit("{connection}"),
		metric.WithDescription("Largest number of open connections the pool allows."))
	if err != nil {
		return err
	}
	timeouts, err := mt.Int64ObservableCounter("db.client.connection.timeouts", metric.WithUnit("{timeout}"),
		metric.WithDescription("Acquires that gave up before a connection was free."))
	if err != nil {
		return err
	}
	_, err = mt.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for name, s := range ps.PoolStats() {
			pool := semconv.DBClientConnectionPoolName(name)
			o.ObserveInt64(count, int64(s.Acquired), metric.WithAttributes(pool, semconv.DBClientConnectionStateUsed))
			o.ObserveInt64(count, int64(s.Idle), metric.WithAttributes(pool, semconv.DBClientConnectionStateIdle))
			o.ObserveInt64(maxConns, int64(s.Max), metric.WithAttributes(pool))
			o.ObserveInt64(timeouts, s.CanceledAcquires, metric.WithAttributes(pool))
		}
		return nil
	}, count, maxConns, timeouts)
	return err
}

// builder creates instruments and keeps the first error.
type builder struct {
	m   metric.Meter
	err error
}

func (b *builder) keep(err error, name string) {
	if err != nil && b.err == nil {
		b.err = fmt.Errorf("instrument %s: %w", name, err)
	}
}

func (b *builder) counter(name, unit, desc string) metric.Int64Counter {
	c, err := b.m.Int64Counter(name, metric.WithUnit(unit), metric.WithDescription(desc))
	b.keep(err, name)
	return c
}

func (b *builder) histogram(name, unit, desc string, buckets []float64) metric.Float64Histogram {
	h, err := b.m.Float64Histogram(name, metric.WithUnit(unit), metric.WithDescription(desc), metric.WithExplicitBucketBoundaries(buckets...))
	b.keep(err, name)
	return h
}

func (b *builder) gauge(name, unit, desc string) metric.Int64ObservableGauge {
	g, err := b.m.Int64ObservableGauge(name, metric.WithUnit(unit), metric.WithDescription(desc))
	b.keep(err, name)
	return g
}

// Handler serves the Prometheus text exposition.
func (m *Metrics) Handler() http.Handler { return m.scrape }

// httpServer returns the HTTP instruments, nil when metrics are off; spans are made either way.
func (m *Metrics) httpServer() *obs.HTTPServer {
	if m == nil {
		return nil
	}
	return m.http
}

func (m *Metrics) check(valid bool, reason consent.Reason) {
	if m == nil {
		return
	}
	attrs := []attribute.KeyValue{attrCheckValid.Bool(valid)}
	if reason != "" {
		attrs = append(attrs, attrCheckReason.String(string(reason)))
	}
	m.checks.Add(context.Background(), 1, metric.WithAttributes(attrs...))
}

func (m *Metrics) event(t consent.EventType) {
	if m != nil {
		m.events.Add(context.Background(), 1, metric.WithAttributes(attrEventType.String(string(t))))
	}
}

// JobRun records one run of a background job. A failed run carries error.type: "timeout" when
// it ran out of time, else "_OTHER".
func (m *Metrics) JobRun(job string, took time.Duration, err error) {
	if m == nil {
		return
	}
	attrs := []attribute.KeyValue{attrJob.String(job)}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		attrs = append(attrs, semconv.ErrorTypeKey.String("timeout"))
	case err != nil:
		attrs = append(attrs, semconv.ErrorTypeOther)
	}
	m.jobDuration.Record(context.Background(), took.Seconds(), metric.WithAttributes(attrs...))
}

// Leader records whether this instance holds the job lock.
func (m *Metrics) Leader(held bool) {
	if m == nil {
		return
	}
	var v int64
	if held {
		v = 1
	}
	m.leader.Store(v)
}

// ConfigReloadFailed counts a failed config reload.
func (m *Metrics) ConfigReloadFailed() {
	if m != nil {
		m.reloadErrors.Add(context.Background(), 1)
	}
}

// feedState reads the per-system feed state at collection time. The query is cached for
// stateTTL so a scrape and an OTLP push close together cost one read.
type feedState struct {
	history *config.History
	store   store.Store

	mu      sync.Mutex
	at      time.Time
	head    int64
	systems []store.SystemStatus
}

const stateTTL = 10 * time.Second

func (c *feedState) read(ctx context.Context, systems []consent.ID) (int64, []store.SystemStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) > stateTTL {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		rows, head, err := c.store.Systems(ctx, systems, time.Hour)
		if err != nil {
			return 0, nil, !c.at.IsZero()
		}
		c.at, c.head, c.systems = time.Now(), head, rows
	}
	return c.head, c.systems, true
}
