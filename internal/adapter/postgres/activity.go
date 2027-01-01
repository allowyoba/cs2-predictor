package postgres

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// Only aggregate values leave the query. A revote stays one prediction.
const activitySQL = `
WITH params AS (SELECT ($1::timestamptz AT TIME ZONE 'UTC')::date AS today),
windows(days) AS (VALUES (1),(7),(30)),
voted AS MATERIALIZED (
 SELECT v.user_id, (v.voted_at AT TIME ZONE 'UTC')::date AS day,
        p.status='CLOSED' AS closed, s.poll_id IS NOT NULL AS settled
 FROM prediction_vote v
 JOIN match_poll p ON p.id=v.poll_id AND p.status IN ('OPEN','CLOSED')
 LEFT JOIN match_settlement s ON s.poll_id=p.id
 WHERE v.voted_at<=$1
), first_days AS (
 SELECT user_id,min(day) AS first_day FROM voted GROUP BY user_id
), cohorts AS (
 SELECT w.days,f.user_id,bool_or(v.user_id IS NOT NULL) AS returned
 FROM first_days f CROSS JOIN windows w CROSS JOIN params p
 LEFT JOIN voted v ON v.user_id=f.user_id AND v.day=f.first_day+w.days
 WHERE f.first_day>=p.today-w.days-30 AND f.first_day<p.today-w.days
 GROUP BY w.days,f.user_id
), activity AS (
 SELECT w.days,count(DISTINCT v.user_id) players,count(v.user_id) predictions,
 count(*) FILTER(WHERE v.closed) closed,count(*) FILTER(WHERE v.closed AND v.settled) settled
 FROM windows w CROSS JOIN params p LEFT JOIN voted v ON v.day>p.today-w.days
 GROUP BY w.days
), reminders AS (
 SELECT count(*) delivered, count(*) FILTER(WHERE v.voted_at>=o.published_at AND v.voted_at<=p.closes_at) answered
 FROM outbox_event o
 JOIN match_poll p ON p.id::text=o.aggregate_id AND p.status IN ('OPEN','CLOSED')
 LEFT JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id::text=o.payload->>'userId'
 WHERE o.event_type='telegram.poll-reminder' AND o.discarded_at IS NULL
 AND o.occurred_at>=$1::timestamptz-interval '2 days'
 AND o.published_at>=$1::timestamptz-interval '24 hours' AND o.published_at<=$1
)
SELECT a.days,a.players,a.predictions,a.closed,a.settled,
 (SELECT count(*) FROM first_days f WHERE f.first_day>p.today-a.days),
 (SELECT count(*) FROM cohorts c WHERE c.days=a.days),
 (SELECT count(*) FROM cohorts c WHERE c.days=a.days AND c.returned),
 COALESCE(n.enabled,0),COALESCE(n.disabled,0),r.delivered,r.answered
 FROM activity a CROSS JOIN params p CROSS JOIN reminders r
 LEFT JOIN LATERAL (
 SELECT sum(enabled) enabled,sum(disabled) disabled FROM personal_notification_activity
 WHERE day>p.today-a.days AND day<=p.today
 ) n ON true ORDER BY a.days`

type ActivitySampler struct {
	pool     *pgxpool.Pool
	clock    common.Clock
	latest   atomic.Pointer[scoring.Activity]
	values   *prometheus.GaugeVec
	up, last prometheus.Gauge
}

func NewActivitySampler(reg *prometheus.Registry, pool *pgxpool.Pool, clock common.Clock) *ActivitySampler {
	a := &ActivitySampler{pool: pool, clock: clock,
		values: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "bot_activity", Help: "Aggregate player and notification activity in fixed windows."}, []string{"window", "measure"}),
		up:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "bot_activity_sampler_up", Help: "Whether the latest aggregate activity read succeeded."}),
		last:   prometheus.NewGauge(prometheus.GaugeOpts{Name: "bot_activity_last_success_timestamp_seconds", Help: "Time of the last successful activity read."}),
	}
	reg.MustRegister(a.values, a.up, a.last)
	return a
}

func (a *ActivitySampler) Activity() (scoring.Activity, bool) {
	if row := a.latest.Load(); row != nil {
		return *row, true
	}
	return scoring.Activity{}, false
}

func (a *ActivitySampler) read(ctx context.Context, at time.Time) (scoring.Activity, error) {
	snapshot := scoring.Activity{At: at}
	rows, err := executor(ctx, a.pool).Query(ctx, activitySQL, snapshot.At)
	if err != nil {
		return snapshot, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		w := &snapshot.Windows[count]
		if err := rows.Scan(&w.Days, &w.Players, &w.Predictions, &w.Closed, &w.Settled, &w.First, &w.Eligible, &w.Returned, &w.OptIns, &w.OptOuts, &snapshot.Reminders, &snapshot.Answered); err != nil {
			return snapshot, err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return snapshot, err
	}
	if count != len(snapshot.Windows) {
		return snapshot, errors.New("incomplete activity snapshot")
	}
	return snapshot, nil
}

func (a *ActivitySampler) Sample(ctx context.Context)       { a.sample(ctx, false) }
func (a *ActivitySampler) SampleShared(ctx context.Context) { a.sample(ctx, true) }
func (a *ActivitySampler) sample(ctx context.Context, shared bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var snapshot scoring.Activity
	var err error
	if shared {
		snapshot, err = gatewaySnapshot(ctx, a.pool, "player-activity:v1", 15*time.Minute, a.read)
	} else {
		snapshot, err = a.read(ctx, a.clock.Now().UTC())
	}
	if err != nil || snapshot.At.IsZero() {
		a.up.Set(0)
		return
	}
	for _, w := range snapshot.Windows {
		window := strconv.Itoa(w.Days) + "d"
		for name, n := range map[string]int{"players": w.Players, "first_players": w.First, "predictions": w.Predictions,
			"closed_predictions": w.Closed, "settled_predictions": w.Settled, "retention_eligible": w.Eligible, "retention_returned": w.Returned,
			"notifications_on": w.OptIns, "notifications_off": w.OptOuts} {
			a.values.WithLabelValues(window, name).Set(float64(n))
		}
		a.values.WithLabelValues(window, "predictions_per_player").Set(w.PerPlayer())
	}
	a.values.WithLabelValues("24h", "reminders_sent").Set(float64(snapshot.Reminders))
	a.values.WithLabelValues("24h", "reminders_answered").Set(float64(snapshot.Answered))
	a.latest.Store(&snapshot)
	a.last.Set(float64(snapshot.At.Unix()))
	a.up.Set(1)
}
