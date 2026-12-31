package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

type queryMeasurement struct {
	start     time.Time
	operation string
}
type queryMeasurementKey struct{}
type DatabaseTracer struct {
	failures *prometheus.CounterVec
	calls    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func NewDatabaseTracer(reg *prometheus.Registry) *DatabaseTracer {
	t := &DatabaseTracer{
		failures: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "database_failures_total", Help: "Failed pgx calls by workload, stage, cause and pool state at return."}, []string{"workload", "stage", "cause", "pool"}),
		calls:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "database_queries_total", Help: "SQL operations, including failed attempts; never includes SQL or arguments."}, []string{"operation", "result"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "database_query_duration_seconds", Help: "PGX query duration including row consumption."}, []string{"operation"}),
	}
	reg.MustRegister(t.calls, t.duration, t.failures)
	return t
}
func sqlOperation(sql string) string {
	// Only inspect the leading word and return a static label, never a slice of the query.
	for first := range strings.FieldsSeq(sql) {
		for _, op := range [...]string{"SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "BEGIN", "COMMIT", "ROLLBACK", "COPY"} {
			if strings.EqualFold(first, op) {
				return op
			}
		}
		break
	}
	return "OTHER"
}
func (t *DatabaseTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, queryMeasurementKey{}, queryMeasurement{time.Now(), sqlOperation(data.SQL)})
}
func (t *DatabaseTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	m, ok := ctx.Value(queryMeasurementKey{}).(queryMeasurement)
	if !ok {
		return
	}
	result := "success"
	if data.Err != nil {
		result = "error"
		t.failure(ctx, "query", data.Err, "unchecked")
	}
	if ctx.Err() != nil {
		result = "canceled"
	}
	t.calls.WithLabelValues(m.operation, result).Inc()
	t.duration.WithLabelValues(m.operation).Observe(time.Since(m.start).Seconds())
}

type databaseWorkloadKey struct{}
type expiredAcquireKey struct{}

var _ pgxpool.AcquireTracer = (*DatabaseTracer)(nil)

// Route names are internal constants. Never use a request path for attribution.
func WithDatabaseRoute(ctx context.Context, route string) context.Context {
	workload := "http"
	switch route {
	case "health_ready", "telegram_webhook":
		workload = route
	default:
		if strings.HasPrefix(route, "miniapp_") {
			workload = "miniapp"
		}
	}
	return context.WithValue(ctx, databaseWorkloadKey{}, workload)
}

func (t *DatabaseTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if ctx.Err() != nil {
		return context.WithValue(ctx, expiredAcquireKey{}, true)
	}
	return ctx
}

func (t *DatabaseTracer) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Err == nil {
		return
	}
	if ctx.Value(expiredAcquireKey{}) != nil {
		t.failure(ctx, "before_acquire", data.Err, "unchecked")
		return
	}
	stats := pool.Stat()
	state := "spare"
	switch {
	case stats.AcquiredConns() >= stats.MaxConns():
		state = "full"
	case stats.ConstructingConns() > 0:
		state = "connecting"
	case stats.IdleConns() > 0:
		state = "idle"
	}
	t.failure(ctx, "acquire", data.Err, state)
}

func (t *DatabaseTracer) failure(ctx context.Context, stage string, err error, state string) {
	workload, _ := ctx.Value(databaseWorkloadKey{}).(string)
	if workload == "" {
		workload = "other"
	}
	cause := "error"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		cause = "deadline"
	case errors.Is(err, context.Canceled):
		cause = "canceled"
	}
	t.failures.WithLabelValues(workload, stage, cause, state).Inc()
}

// Startup tasks run once and have no periodic scheduler registration.
func WithStartupTask(ctx context.Context, name string) context.Context {
	switch name {
	case "cache-hltv", "cache-valve-apify", "search-key-backfill", "release-announcement":
		return context.WithValue(ctx, databaseWorkloadKey{}, name)
	default:
		return ctx
	}
}
