package app

import (
	"context"
	"cs2predictor/internal/platform/common"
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

// StateSampler publishes one complete snapshot; failed reads preserve the last good values.
type StateSampler struct {
	pool   *pgxpool.Pool
	values *prometheus.GaugeVec
	up     prometheus.Gauge
	last   prometheus.Gauge
}

func NewStateSampler(reg *prometheus.Registry, pool *pgxpool.Pool) *StateSampler {
	s := &StateSampler{pool: pool,
		values: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "bot_database_state", Help: "Cached database snapshot; inspect sampler health and freshness before use."}, []string{"state"}),
		up:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "bot_database_sampler_up", Help: "Whether the most recent database state read succeeded."}),
		last:   prometheus.NewGauge(prometheus.GaugeOpts{Name: "bot_database_sampler_last_success_timestamp_seconds", Help: "Last complete state snapshot time."})}
	reg.MustRegister(s.values, s.up, s.last)
	return s
}
func (s *StateSampler) Sample(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var due, deferred, dead, age, priced, modes, budgetDay, budgetMonth, menuAge float64
	err := s.pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM outbox_event WHERE published_at IS NULL AND discarded_at IS NULL AND attempts<$1 AND next_attempt_at<=now()),
 (SELECT count(*) FROM outbox_event WHERE published_at IS NULL AND discarded_at IS NULL AND attempts<$1 AND next_attempt_at>now()),
 (SELECT count(*) FROM outbox_event WHERE published_at IS NULL AND discarded_at IS NULL AND attempts>=$1),
 (SELECT COALESCE(EXTRACT(EPOCH FROM now()-min(occurred_at)),0) FROM outbox_event WHERE published_at IS NULL AND discarded_at IS NULL AND attempts<$1 AND next_attempt_at<=now()),
 (SELECT count(*) FROM poll_odds_snapshot),
 (SELECT count(*) FROM event_odds_mode WHERE enabled),
 (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='ODDSPAPI' AND day=(now() AT TIME ZONE 'UTC')::date),
 (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='ODDSPAPI' AND day>=date_trunc('month',now() AT TIME ZONE 'UTC')::date),
 (SELECT COALESCE(EXTRACT(EPOCH FROM now()-LEAST(
   (SELECT min(created_at) FROM chat_menu_message),
   (SELECT min(created_at) FROM private_menu_message))),0))`, common.OutboxMaxAttempts).Scan(&due, &deferred, &dead, &age, &priced, &modes, &budgetDay, &budgetMonth, &menuAge)
	if err != nil {
		s.up.Set(0)
		return
	}
	for name, value := range map[string]float64{"outbox_due": due, "outbox_deferred": deferred, "outbox_exhausted": dead, "outbox_oldest_due_age_seconds": age, "odds_priced_polls": priced, "odds_enabled_event_chat_pairs": modes, "odds_requests_today": budgetDay, "odds_requests_month": budgetMonth, "menu_oldest_age_seconds": menuAge} {
		s.values.WithLabelValues(name).Set(value)
	}
	s.up.Set(1)
	s.last.Set(float64(time.Now().Unix()))
}
