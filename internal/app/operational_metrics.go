package app

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// RegisterRuntimeMetrics uses pool snapshots only; scraping never queries PostgreSQL.
func RegisterRuntimeMetrics(reg *prometheus.Registry, pool *pgxpool.Pool) {
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	for _, item := range []struct {
		name, help string
		value      func() float64
	}{
		{"database_pool_connections", "Current pool connections.", func() float64 { return float64(pool.Stat().TotalConns()) }},
		{"database_pool_acquired_connections", "Connections currently in use.", func() float64 { return float64(pool.Stat().AcquiredConns()) }},
		{"database_pool_max_connections", "Configured pool capacity.", func() float64 { return float64(pool.Stat().MaxConns()) }},
		{"database_pool_acquires_total", "Successful connection acquisitions.", func() float64 { return float64(pool.Stat().AcquireCount()) }},
		{"database_pool_empty_acquire_wait_seconds_total", "Cumulative wait for successful acquisitions when the pool was empty.", func() float64 { return pool.Stat().EmptyAcquireWaitTime().Seconds() }},
		{"database_pool_acquire_wait_seconds_total", "Cumulative connection acquisition duration.", func() float64 { return pool.Stat().AcquireDuration().Seconds() }},
		{"database_pool_canceled_acquires_total", "Canceled connection acquisitions.", func() float64 { return float64(pool.Stat().CanceledAcquireCount()) }},
		{"database_pool_empty_acquires_total", "Acquisitions that waited for a connection.", func() float64 { return float64(pool.Stat().EmptyAcquireCount()) }},
	} {
		if strings.HasSuffix(item.name, "_total") {
			reg.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: item.name, Help: item.help}, item.value))
		} else {
			reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: item.name, Help: item.help}, item.value))
		}
	}
}

// Prometheus needs a baseline to see the first increase on a rare outcome.
func (m *Metrics) initAlertCounters() {
	m.BusinessCalls.WithLabelValues("poll_deadline_lock", "timeout")
	m.OddsFetch.WithLabelValues("quota_exhausted")
	initProvider := func(provider string) {
		for _, result := range []string{"response", "transport_error", "client_error", "server_error", "rate_limited"} {
			m.ClientRequests.WithLabelValues(provider, result)
		}
	}
	for _, provider := range providerDomains {
		initProvider(provider)
	}
	initProvider("other")
}

// RegisterJob exposes the timeout baseline only for enabled jobs.
func (m *Metrics) RegisterJob(name string) {
	m.JobRuns.WithLabelValues(name, "timeout")
}

// ObserveJob measures callback completion, not business success: jobs can handle errors internally.
func (m *Metrics) ObserveJob(ctx context.Context, name string, fn func(context.Context)) {
	start := time.Now()
	m.JobRunning.WithLabelValues(name).Inc()
	result := "returned"
	defer func() {
		m.JobRunning.WithLabelValues(name).Dec()
		if ctx.Err() != nil {
			result = "canceled"
			if ctx.Err() == context.DeadlineExceeded {
				result = "timeout"
			}
		}
		if p := recover(); p != nil {
			m.JobRuns.WithLabelValues(name, "panic").Inc()
			m.JobDuration.WithLabelValues(name).Observe(time.Since(start).Seconds())
			panic(p)
		}
		m.JobRuns.WithLabelValues(name, result).Inc()
		m.JobDuration.WithLabelValues(name).Observe(time.Since(start).Seconds())
		m.RecordJobRun(name, time.Now())
	}()
	fn(context.WithValue(ctx, databaseWorkloadKey{}, name))
}

type measuredTransport struct {
	next    http.RoundTripper
	metrics *Metrics
}

// InstrumentTransport never exports paths, query strings, tokens or arbitrary hosts.
func (m *Metrics) InstrumentTransport(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return measuredTransport{next: next, metrics: m}
}

var providerDomains = map[string]string{
	"pandascore.co": "pandascore", "oddspapi.io": "oddspapi", "apify.com": "apify",
	"opendota.com": "opendota", "telegram.org": "telegram", "hltv.org": "hltv",
}

func providerHost(host string) string {
	for suffix, provider := range providerDomains {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return provider
		}
	}
	return "other"
}

func (t measuredTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.next.RoundTrip(req)
	result := "transport_error"
	if err == nil && resp != nil {
		switch {
		case resp.StatusCode == 429:
			result = "rate_limited"
		case resp.StatusCode >= 500:
			result = "server_error"
		case resp.StatusCode >= 400:
			result = "client_error"
		default:
			result = "response"
		}
	}
	provider := providerHost(req.URL.Hostname())
	t.metrics.ClientRequests.WithLabelValues(provider, result).Inc()
	t.metrics.ClientDuration.WithLabelValues(provider).Observe(time.Since(start).Seconds())
	return resp, err
}
