package api

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// Metrics are the Prometheus series of design section 18. Every method is safe on a nil
// receiver so callers need not check whether metrics are enabled.
type Metrics struct {
	reg          *prometheus.Registry
	requests     *prometheus.CounterVec
	duration     *prometheus.HistogramVec
	checks       *prometheus.CounterVec
	events       *prometheus.CounterVec
	jobRuns      *prometheus.CounterVec
	jobDuration  *prometheus.HistogramVec
	leader       prometheus.Gauge
	reloadErrors prometheus.Counter
}

// NewMetrics registers the series. history and st feed the gauges read at scrape time: the
// config version in force, and the feed head, lag and unacknowledged stops per system.
func NewMetrics(history *config.History, st store.Store) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "consent_http_requests_total",
			Help: "HTTP requests by route and status."}, []string{"route", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "consent_http_duration_seconds",
			Help: "HTTP request duration by route.", Buckets: prometheus.ExponentialBuckets(0.001, 2, 14)}, []string{"route"}),
		checks: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "consent_checks_total",
			Help: "Check results by validity and reason."}, []string{"valid", "reason"}),
		events: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "consent_events_total",
			Help: "Events appended through the API, by type."}, []string{"type"}),
		jobRuns: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "consent_job_runs_total",
			Help: "Background job runs by job and result (ok or error)."}, []string{"job", "result"}),
		jobDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "consent_job_duration_seconds",
			Help: "Background job duration.", Buckets: prometheus.ExponentialBuckets(0.001, 4, 10)}, []string{"job"}),
		leader: prometheus.NewGauge(prometheus.GaugeOpts{Name: "consent_leader",
			Help: "1 while this instance holds the job lock, else 0."}),
		reloadErrors: prometheus.NewCounter(prometheus.CounterOpts{Name: "consent_config_reload_errors_total",
			Help: "Failed config reloads on this instance."}),
	}
	m.reg.MustRegister(m.requests, m.duration, m.checks, m.events, m.jobRuns, m.jobDuration, m.leader, m.reloadErrors,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		&stateCollector{history: history, store: st})
	if ps, ok := st.(store.PoolStatter); ok {
		m.reg.MustRegister(&poolCollector{pools: ps})
	}
	return m
}

// Handler serves the Prometheus text exposition.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

func (m *Metrics) request(route string, status int, took time.Duration) {
	if m == nil {
		return
	}
	m.requests.WithLabelValues(route, strconv.Itoa(status)).Inc()
	m.duration.WithLabelValues(route).Observe(took.Seconds())
}

func (m *Metrics) check(valid bool, reason consent.Reason) {
	if m != nil {
		m.checks.WithLabelValues(strconv.FormatBool(valid), string(reason)).Inc()
	}
}

func (m *Metrics) event(t consent.EventType) {
	if m != nil {
		m.events.WithLabelValues(string(t)).Inc()
	}
}

// JobRun records one run of a background job.
func (m *Metrics) JobRun(job string, took time.Duration, err error) {
	if m == nil {
		return
	}
	result := "ok"
	if err != nil {
		result = "error"
	}
	m.jobRuns.WithLabelValues(job, result).Inc()
	m.jobDuration.WithLabelValues(job).Observe(took.Seconds())
}

// Leader records whether this instance holds the job lock.
func (m *Metrics) Leader(held bool) {
	if m == nil {
		return
	}
	v := 0.0
	if held {
		v = 1
	}
	m.leader.Set(v)
}

// ConfigReloadFailed counts a failed config reload.
func (m *Metrics) ConfigReloadFailed() {
	if m != nil {
		m.reloadErrors.Inc()
	}
}

// stateCollector reads the config version and the per-system feed state when scraped. The
// feed query is cached for stateTTL so a burst of scrapes costs one read.
type stateCollector struct {
	history *config.History
	store   store.Store

	mu      sync.Mutex
	at      time.Time
	head    int64
	systems []store.SystemStatus
}

const stateTTL = 10 * time.Second

var (
	configVersionDesc = prometheus.NewDesc("consent_config_version", "Config version in force on this instance.", nil, nil)
	feedHeadDesc      = prometheus.NewDesc("consent_feed_head", "Highest feed sequence number assigned.", nil, nil)
	feedLagDesc       = prometheus.NewDesc("consent_feed_lag", "Feed sequence numbers a system has not yet read.", []string{"system"}, nil)
	unackedDesc       = prometheus.NewDesc("consent_unacked_stops", "Stop events a system has not acknowledged.", []string{"system"}, nil)
)

func (c *stateCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{configVersionDesc, feedHeadDesc, feedLagDesc, unackedDesc} {
		ch <- d
	}
}

func (c *stateCollector) Collect(ch chan<- prometheus.Metric) {
	if cur := c.history.Current(); cur != nil {
		ch <- prometheus.MustNewConstMetric(configVersionDesc, prometheus.GaugeValue, float64(cur.Number))
		c.feed(cur.Bundle.File.SystemIDs(), ch)
	}
}

func (c *stateCollector) feed(systems []consent.ID, ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) > stateTTL {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rows, head, err := c.store.Systems(ctx, systems, time.Hour)
		if err != nil {
			return
		}
		c.at, c.head, c.systems = time.Now(), head, rows
	}
	ch <- prometheus.MustNewConstMetric(feedHeadDesc, prometheus.GaugeValue, float64(c.head))
	for _, s := range c.systems {
		ch <- prometheus.MustNewConstMetric(feedLagDesc, prometheus.GaugeValue, float64(s.Lag), string(s.System))
		ch <- prometheus.MustNewConstMetric(unackedDesc, prometheus.GaugeValue, float64(s.Unacked), string(s.System))
	}
}

// poolCollector exposes the connection pool gauges and counters at scrape time.
type poolCollector struct{ pools store.PoolStatter }

var (
	poolConnsDesc = prometheus.NewDesc("consent_db_pool_connections", "Pool connections by state (acquired or idle).", []string{"pool", "state"}, nil)
	poolMaxDesc   = prometheus.NewDesc("consent_db_pool_max_connections", "Configured pool size.", []string{"pool"}, nil)
	poolEmptyDesc = prometheus.NewDesc("consent_db_pool_empty_acquires_total", "Acquires that had to wait for a free connection.", []string{"pool"}, nil)
	poolWaitDesc  = prometheus.NewDesc("consent_db_pool_acquire_wait_seconds_total", "Total time spent waiting to acquire a connection.", []string{"pool"}, nil)
)

func (c *poolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{poolConnsDesc, poolMaxDesc, poolEmptyDesc, poolWaitDesc} {
		ch <- d
	}
}

func (c *poolCollector) Collect(ch chan<- prometheus.Metric) {
	for name, s := range c.pools.PoolStats() {
		ch <- prometheus.MustNewConstMetric(poolConnsDesc, prometheus.GaugeValue, float64(s.Acquired), name, "acquired")
		ch <- prometheus.MustNewConstMetric(poolConnsDesc, prometheus.GaugeValue, float64(s.Idle), name, "idle")
		ch <- prometheus.MustNewConstMetric(poolMaxDesc, prometheus.GaugeValue, float64(s.Max), name)
		ch <- prometheus.MustNewConstMetric(poolEmptyDesc, prometheus.CounterValue, float64(s.EmptyAcquires), name)
		ch <- prometheus.MustNewConstMetric(poolWaitDesc, prometheus.CounterValue, s.AcquireWait.Seconds(), name)
	}
}
