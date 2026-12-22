package postgres

import (
	"context"
	"time"

	"cs2predictor/internal/platform/common"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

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
	var due, deferred, dead, age, priced, modes, budgetDay, budgetMonth, menuAge, settlementCount, settlementAge, surveyOverdue float64
	err := s.pool.QueryRow(ctx, `WITH unavailable AS (`+unavailableOutboxRecipients+`), backlog AS (
 SELECT attempts, occurred_at, CASE WHEN attempts<$1 THEN
   next_attempt_at<=now() AND `+outboxRecipientReadySQL+` END AS ready
 FROM outbox_event o WHERE published_at IS NULL AND discarded_at IS NULL
 AND (o.event_type NOT LIKE 'telegram.%' OR NOT EXISTS (
   SELECT 1 FROM unavailable d WHERE `+unavailableOutboxDelivery+`
 ))
 ), settlement_backlog AS (
 SELECT count(*) AS pending, COALESCE(EXTRACT(EPOCH FROM now()-min(enqueued_at)),0) AS oldest_age
 FROM pending_match_settlement
 )
 SELECT count(*) FILTER (WHERE ready), count(*) FILTER (WHERE NOT ready),
        count(*) FILTER (WHERE attempts>=$1),
        COALESCE(EXTRACT(EPOCH FROM now()-min(occurred_at) FILTER (WHERE ready)),0),
 (SELECT count(*) FROM poll_odds_snapshot),
 (SELECT count(*) FROM event_odds_mode WHERE enabled),
 (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='ODDSPAPI' AND day=(now() AT TIME ZONE 'UTC')::date),
 (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='ODDSPAPI' AND day>=date_trunc('month',now() AT TIME ZONE 'UTC')::date),
 (SELECT COALESCE(EXTRACT(EPOCH FROM now()-LEAST(
   (SELECT min(created_at) FROM chat_menu_message),
   (SELECT min(created_at) FROM private_menu_message))),0)),
 (SELECT pending FROM settlement_backlog),
 (SELECT oldest_age FROM settlement_backlog),
 (SELECT count(*) FROM settings_survey_poll WHERE completed_at IS NULL
  AND jsonb_typeof(payload->'closeDate')='number'
  AND (payload->'closeDate') < to_jsonb(extract(epoch FROM now()-interval '5 minutes'))) FROM backlog`, common.OutboxMaxAttempts).Scan(&due, &deferred, &dead, &age, &priced, &modes, &budgetDay, &budgetMonth, &menuAge, &settlementCount, &settlementAge, &surveyOverdue)
	if err != nil {
		s.up.Set(0)
		return
	}
	for name, value := range map[string]float64{"survey_overdue": surveyOverdue, "outbox_due": due, "outbox_deferred": deferred, "outbox_exhausted": dead, "outbox_oldest_due_age_seconds": age, "odds_priced_polls": priced, "odds_enabled_event_chat_pairs": modes, "odds_requests_today": budgetDay, "odds_requests_month": budgetMonth, "menu_oldest_age_seconds": menuAge, "settlement_pending": settlementCount, "settlement_oldest_age_seconds": settlementAge} {
		s.values.WithLabelValues(name).Set(value)
	}
	s.up.Set(1)
	s.last.Set(float64(time.Now().Unix()))
}
