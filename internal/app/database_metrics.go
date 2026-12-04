package app

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
)

type queryMeasurement struct {
	start     time.Time
	operation string
}
type queryMeasurementKey struct{}
type DatabaseTracer struct {
	calls    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func NewDatabaseTracer(reg *prometheus.Registry) *DatabaseTracer {
	t := &DatabaseTracer{
		calls:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "database_queries_total", Help: "SQL operations, including failed attempts; never includes SQL or arguments."}, []string{"operation", "result"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "database_query_duration_seconds", Help: "PGX query duration including row consumption."}, []string{"operation"}),
	}
	reg.MustRegister(t.calls, t.duration)
	return t
}
func sqlOperation(sql string) string {
	fields := strings.Fields(sql)
	if len(fields) == 0 {
		return "OTHER"
	}
	switch op := strings.ToUpper(fields[0]); op {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "WITH", "BEGIN", "COMMIT", "ROLLBACK", "COPY":
		return op
	default:
		return "OTHER"
	}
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
	}
	if ctx.Err() != nil {
		result = "canceled"
	}
	t.calls.WithLabelValues(m.operation, result).Inc()
	t.duration.WithLabelValues(m.operation).Observe(time.Since(m.start).Seconds())
}
