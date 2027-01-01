package postgres

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"cybersport-predictor/internal/platform/common"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// StateSampler publishes one complete snapshot; failed reads preserve the last good values.
type StateSampler struct {
	pool   *pgxpool.Pool
	health atomic.Pointer[common.DeliveryHealth]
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
func (s *StateSampler) DeliveryHealth() (common.DeliveryHealth, bool) {
	if h := s.health.Load(); h != nil {
		return *h, true
	}
	return common.DeliveryHealth{}, false
}

// Keep the scheduler's audience rules, with the same snapshot time as the other gauges.
var urgentPublicationSQL = strings.NewReplacer("$1", "now()", "$2", "(now()+interval '10 minutes')").Replace(duePollPublications)

// Only the compile-time retry limit varies across builds. With no parameters
// PostgreSQL can reuse the prepared plan from the first sample on each connection.
var databaseStateSQL = strings.ReplaceAll(`WITH unavailable AS (`+unavailableOutboxRecipients+`), backlog AS (
 SELECT attempts, occurred_at, CASE WHEN attempts<$1 THEN
   next_attempt_at<=now() AND `+outboxRecipientReadySQL+` END AS ready
 FROM outbox_event o WHERE published_at IS NULL AND discarded_at IS NULL
 AND (o.event_type NOT LIKE 'telegram.%' OR NOT EXISTS (
   SELECT 1 FROM unavailable d WHERE `+unavailableOutboxDelivery+`
 ))
 ), settlement_backlog AS (
 SELECT count(*) AS pending, COALESCE(EXTRACT(EPOCH FROM now()-min(enqueued_at)),0) AS oldest_age
 FROM pending_match_settlement
 ), gaps AS (
 SELECT count(*) FILTER (WHERE u.scored AND u.teams_match AND q.match_id IS NULL) AS lost,
        count(*) FILTER (WHERE NOT u.teams_match OR NOT u.scored) AS review
 FROM (`+unsettledPublishedPolls+`) u
 LEFT JOIN pending_match_settlement q ON q.match_id=u.match_id
 ), integrity AS (`+voteIntegrity+`), deliveries AS (
 SELECT count(*) FILTER(WHERE state='ready') ready,
        count(*) FILTER(WHERE state='held') held,
        count(*) FILTER(WHERE state='retry') retry,
        count(*) FILTER(WHERE state='deferred') deferred,
        count(*) FILTER(WHERE state='confirmed') confirmed,
        count(*) FILTER(WHERE state='uncertain') uncertain
 FROM (`+resultDeliveryState+`) states
 ), publications AS (
 SELECT count(*) AS samples,
        count(*) FILTER (WHERE p.published_at>=LEAST(p.closes_at,m.actual_started_at)) AS late
 FROM match_poll p JOIN esport_match m ON m.id=p.match_id
 WHERE p.status<>'CANCELLED' AND p.published_at>=now()-interval '24 hours'
 ), detected AS (
 SELECT EXTRACT(EPOCH FROM m.result_observed_at-m.finished_at) AS seconds
 FROM esport_match m
 WHERE m.result_observed_at BETWEEN now()-interval '24 hours' AND now() AND m.finished_at<=m.result_observed_at
   AND EXISTS(SELECT 1 FROM match_poll p JOIN match_settlement ms ON ms.poll_id=p.id
     WHERE p.match_id=m.id AND p.status='CLOSED' AND p.telegram_message_id IS NOT NULL AND ms.revision=1)
   AND NOT EXISTS(SELECT 1 FROM match_poll p JOIN match_settlement ms ON ms.poll_id=p.id
     WHERE p.match_id=m.id AND ms.settled_at<m.result_observed_at)
 ), requests AS (
 `+pandaScoreWindow+`
 ), daily_requests AS (
 SELECT provider, attempts, (now() AT TIME ZONE 'UTC')::date-day AS age
 FROM provider_request_budget
 WHERE provider IN ('PANDASCORE_REGULAR','PANDASCORE_DEADLINE') AND day>=(now() AT TIME ZONE 'UTC')::date-1
 ), receipts AS (
 SELECT p.id,o.occurred_at,d.created_at
 FROM outbox_event o
 JOIN telegram_delivery_receipt d ON d.delivery_key=o.id::text
 JOIN match_poll p ON p.id::text=o.aggregate_id
 WHERE o.event_type='telegram.match-result' AND o.aggregate_type='MATCH_POLL' AND o.discarded_at IS NULL
   AND o.occurred_at>=now()-interval '30 days'
   AND p.chat_id::text=o.payload->>'chatId' AND p.telegram_message_id::text=o.payload->>'replyToMessageId'
 UNION ALL
 SELECT result_poll_id,result_queued_at,created_at FROM telegram_delivery_receipt
 WHERE result_poll_id IS NOT NULL AND result_queued_at>=now()-interval '30 days'
 ), delivered AS (
 SELECT p.id,min(d.occurred_at) queued,EXTRACT(EPOCH FROM min(d.created_at)-m.result_observed_at) AS seconds
 FROM receipts d JOIN match_poll p ON p.id=d.id
 JOIN match_settlement s ON s.poll_id=p.id AND s.revision=1 AND NOT s.needs_vote_recount
 JOIN esport_match m ON m.id=p.match_id
 WHERE p.status='CLOSED' AND m.result_observed_at<=s.settled_at AND m.result_observed_at<=d.occurred_at
   AND d.created_at BETWEEN d.occurred_at AND now() AND p.telegram_message_id IS NOT NULL
 GROUP BY p.id,m.result_observed_at
 ), queue AS (
 SELECT count(*) FILTER (WHERE ready) due, count(*) FILTER (WHERE NOT ready) deferred,
        count(*) FILTER (WHERE attempts>=$1) dead,
        COALESCE(EXTRACT(EPOCH FROM now()-min(occurred_at) FILTER (WHERE ready)),0) oldest
 FROM backlog
 )
 SELECT queue.due,queue.deferred,queue.dead,queue.oldest,
 (SELECT count(*) FROM poll_odds_snapshot),
 (SELECT count(*) FROM event_odds_mode WHERE enabled),
 (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='ODDSPAPI' AND day=(now() AT TIME ZONE 'UTC')::date),
 (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='ODDSPAPI' AND day>=date_trunc('month',now() AT TIME ZONE 'UTC')::date),
 (SELECT COALESCE(EXTRACT(EPOCH FROM now()-LEAST(
   (SELECT min(created_at) FROM chat_menu_message),
   (SELECT min(created_at) FROM private_menu_message))),0)),
 (SELECT pending FROM settlement_backlog),
 (SELECT oldest_age FROM settlement_backlog),
 (SELECT lost FROM gaps), (SELECT review FROM gaps),
 (SELECT count(*) FROM match_poll WHERE status='OPEN' AND closes_at < now()-interval '1 minute'
  AND telegram_message_id IS NOT NULL),
 (SELECT count(DISTINCT match_id) FROM (`+archivedWithoutResult+`) a),
 deliveries.ready, deliveries.held, deliveries.retry, deliveries.deferred, deliveries.confirmed, deliveries.uncertain,
 (SELECT samples FROM publications),(SELECT late FROM publications),
 (SELECT votes FROM integrity),(SELECT missing FROM integrity),(SELECT mismatched FROM integrity),
 (SELECT incorrect FROM integrity),(SELECT buffered FROM integrity),
 (SELECT count(*) FROM detected),
 (SELECT COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY seconds),0) FROM detected),
 (SELECT regular FROM requests),(SELECT urgent FROM requests),(SELECT CASE WHEN available IS NULL THEN -1 ELSE greatest(0,available) END FROM requests),
 COALESCE((SELECT attempts FROM daily_requests WHERE provider='PANDASCORE_REGULAR' AND age=0),0),
 COALESCE((SELECT attempts FROM daily_requests WHERE provider='PANDASCORE_DEADLINE' AND age=0),0),
 COALESCE((SELECT attempts FROM daily_requests WHERE provider='PANDASCORE_REGULAR' AND age=1),0),
 COALESCE((SELECT attempts FROM daily_requests WHERE provider='PANDASCORE_DEADLINE' AND age=1),0),
 (SELECT count(*) FROM delivered WHERE queued>=now()-interval '24 hours'),
 (SELECT COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY seconds),0) FROM delivered WHERE queued>=now()-interval '24 hours'),
 (SELECT count(*) FROM delivered WHERE queued>=now()-interval '7 days'),
 (SELECT COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY seconds),0) FROM delivered WHERE queued>=now()-interval '7 days'),
 (SELECT count(*) FROM delivered),
 (SELECT COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY seconds),0) FROM delivered),
 (SELECT count(*) FROM settings_survey_poll WHERE completed_at IS NULL
  AND jsonb_typeof(payload->'closeDate')='number'
  AND (payload->'closeDate') < to_jsonb(extract(epoch FROM now()-interval '5 minutes'))),
 (SELECT count(*) FROM settings_survey_poll s
  WHERE s.completed_at<now()-interval '5 minutes'
  AND s.payload->>'countsSource' IN ('telegram_reply','telegram_update','telegram_edit')
  AND NOT (s.payload ? 'resultSentAt')
  AND NOT EXISTS (SELECT 1 FROM outbox_event e WHERE e.aggregate_id=s.poll_id
        AND e.event_type='telegram.settings-survey-result' AND e.attempts=0 AND e.next_attempt_at>now()
        AND e.published_at IS NULL AND e.discarded_at IS NULL)),
 (SELECT count(*) FROM annual_election WHERE NOT closed AND NOT finished AND poll_id IS NOT NULL
  AND deadline<now()-interval '5 minutes'),
 (SELECT count(*) FROM match_poll_attempt a JOIN match_poll p ON p.id=a.poll_id
  WHERE p.status='OPEN' AND a.attempted_at<now()-interval '2 minutes'),
 (SELECT count(*) FROM annual_election WHERE send_attempt IS NOT NULL),
 (SELECT count(DISTINCT v.telegram_poll_id) FROM early_telegram_vote v
  WHERE v.received_at<now()-interval '5 minutes'
  AND NOT EXISTS (SELECT FROM match_poll p WHERE p.telegram_poll_id=v.telegram_poll_id)
  AND NOT EXISTS (SELECT FROM annual_election e WHERE e.poll_id=v.telegram_poll_id)
  AND NOT EXISTS (SELECT FROM settings_survey_poll s WHERE s.poll_id=v.telegram_poll_id)),
 (SELECT count(*) FROM recurring_job WHERE scheduled_at<now()-interval '5 minutes'),
 (SELECT count(*) FROM recurring_job WHERE failed_at>=now()-interval '15 minutes'),
 (SELECT count(*) FROM (`+urgentPublicationSQL+`) due WHERE scheduled_at<=now()+interval '10 minutes')
 FROM queue CROSS JOIN deliveries`, "$1", strconv.Itoa(common.OutboxMaxAttempts))

type stateSnapshot struct {
	Health common.DeliveryHealth
	Values map[string]float64
}

func (s *StateSampler) read(ctx context.Context, now time.Time) (stateSnapshot, error) {
	var health common.DeliveryHealth
	var checks []awardCheck
	var weekSamples, weekP95, monthSamples, monthP95 float64
	var urgent, published, late float64
	var remainingRequests, discoverySamples, discoveryP95, regularRequests, deadlineRequests float64
	var regularToday, deadlineToday, regularYesterday, deadlineYesterday float64
	var lost, review, overdueClose, missingScore, delivered, deliveryP95 float64
	var due, deferred, dead, age, priced, modes, budgetDay, budgetMonth, menuAge, settlementCount, settlementAge float64
	var matchAttempts, electionAttempts, unlinkedPolls, staleJobs, failedJobs float64
	var surveyOverdue, summaryOverdue, electionOverdue float64
	err := executor(ctx, s.pool).QueryRow(ctx, databaseStateSQL).Scan(
		&due, &deferred, &dead, &age, &priced, &modes, &budgetDay, &budgetMonth, &menuAge,
		&settlementCount, &settlementAge, &lost, &review, &overdueClose, &missingScore,
		&health.Ready, &health.Held, &health.Retry, &health.Deferred, &health.Confirmed, &health.Uncertain,
		&published, &late, &health.Votes, &health.MissingVotes, &health.MismatchedVotes, &checks, &health.StuckVotes,
		&discoverySamples, &discoveryP95, &regularRequests, &deadlineRequests, &remainingRequests,
		&regularToday, &deadlineToday, &regularYesterday, &deadlineYesterday,
		&delivered, &deliveryP95, &weekSamples, &weekP95, &monthSamples, &monthP95, &surveyOverdue, &summaryOverdue, &electionOverdue, &matchAttempts, &electionAttempts, &unlinkedPolls, &staleJobs, &failedJobs, &urgent)
	if err != nil {
		return stateSnapshot{}, err
	}
	for _, check := range checks {
		if check.inconsistent() {
			health.AwardErrors += check.Total
		}
	}
	health.At = now
	health.Missing, health.Published, health.Late, health.Overdue = int(urgent), int(published), int(late), int(overdueClose)
	health.Pending, health.Lost, health.Review, health.Archived = int(settlementCount), int(lost), int(review), int(missingScore)
	health.OldestSeconds = settlementAge
	health.DetectionSamples, health.DetectionP95 = int(discoverySamples), discoveryP95
	health.DeliverySamples, health.DeliveryP95 = int(delivered), deliveryP95
	values := map[string]float64{
		"result_delivery_ready": float64(health.Ready), "result_delivery_held": float64(health.Held),
		"result_delivery_retry": float64(health.Retry), "result_delivery_deferred": float64(health.Deferred),
		"result_delivery_confirmed_pending": float64(health.Confirmed), "result_delivery_uncertain": float64(health.Uncertain),
		"poll_publication_missing_10m": urgent, "poll_published_24h": published, "poll_published_late_24h": late,
		"vote_expected_30d": float64(health.Votes), "vote_missing_30d": float64(health.MissingVotes),
		"vote_mismatch_30d": float64(health.MismatchedVotes), "award_inconsistent_30d": float64(health.AwardErrors),
		"early_vote_overdue":           float64(health.StuckVotes),
		"result_detection_samples_24h": discoverySamples, "result_detection_p95_seconds_24h": discoveryP95,
		"pandascore_observed_remaining_1h": remainingRequests,
		"pandascore_regular_peak_1h":       regularRequests, "pandascore_deadline_peak_1h": deadlineRequests,
		"pandascore_regular_reserved_today": regularToday, "pandascore_deadline_reserved_today": deadlineToday,
		"pandascore_regular_reserved_yesterday": regularYesterday, "pandascore_deadline_reserved_yesterday": deadlineYesterday,
		"result_delivery_samples_7d": weekSamples, "result_delivery_p95_seconds_7d": weekP95,
		"result_delivery_samples_30d": monthSamples, "result_delivery_p95_seconds_30d": monthP95,
		"result_delivery_samples_24h": delivered, "result_delivery_p95_seconds_24h": deliveryP95,
		"settlement_missing_job": lost, "settlement_manual_review": review,
		"unlinked_vote_polls":  unlinkedPolls,
		"recurring_jobs_stale": staleJobs, "recurring_jobs_failed_15m": failedJobs,
		"match_poll_unconfirmed": matchAttempts, "annual_poll_reserved": electionAttempts,
		"poll_overdue_close": overdueClose, "finished_event_missing_result": missingScore,
		"survey_overdue": surveyOverdue, "survey_summary_overdue": summaryOverdue, "annual_election_overdue": electionOverdue,
		"outbox_due": due, "outbox_deferred": deferred, "outbox_exhausted": dead, "outbox_oldest_due_age_seconds": age, "odds_priced_polls": priced, "odds_enabled_event_chat_pairs": modes, "odds_requests_today": budgetDay, "odds_requests_month": budgetMonth, "menu_oldest_age_seconds": menuAge, "settlement_pending": settlementCount, "settlement_oldest_age_seconds": settlementAge}
	return stateSnapshot{Health: health, Values: values}, nil
}

func (s *StateSampler) Sample(ctx context.Context)       { s.sample(ctx, false) }
func (s *StateSampler) SampleShared(ctx context.Context) { s.sample(ctx, true) }
func (s *StateSampler) sample(ctx context.Context, shared bool) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var snap stateSnapshot
	var err error
	if shared {
		snap, err = gatewaySnapshot(ctx, s.pool, "database-state:v1", time.Minute, s.read)
	} else {
		snap, err = s.read(ctx, time.Now().UTC())
	}
	if err != nil || snap.Health.At.IsZero() || len(snap.Values) == 0 {
		s.health.Store(nil)
		s.up.Set(0)
		return
	}
	s.health.Store(&snap.Health)
	for name, value := range snap.Values {
		s.values.WithLabelValues(name).Set(value)
	}
	s.up.Set(1)
	s.last.Set(float64(snap.Health.At.Unix()))
}
