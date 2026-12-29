package app

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds every Prometheus collector the app emits: sync-job
// outcomes and entity counts, provider call results/latency, poll
// lifecycle events, and outbox delivery results.
type Metrics struct {
	BusinessCalls      *prometheus.CounterVec
	BusinessDuration   *prometheus.HistogramVec
	BusinessItems      *prometheus.CounterVec
	RankingOutcomes    *prometheus.CounterVec
	RankingItems       *prometheus.CounterVec
	RankingLastSuccess *prometheus.GaugeVec
	OddsFetch          *prometheus.CounterVec
	JobRuns            *prometheus.CounterVec
	JobRunning         *prometheus.GaugeVec
	JobDuration        *prometheus.HistogramVec
	ClientRequests     *prometheus.CounterVec
	ClientDuration     *prometheus.HistogramVec
	OddsPreparation    *prometheus.CounterVec
	HTTPInflight       *prometheus.GaugeVec
	SyncRuns           *prometheus.CounterVec
	SyncEntities       *prometheus.HistogramVec
	ProviderCalls      *prometheus.CounterVec
	ProviderLatency    *prometheus.HistogramVec
	PredictionPolls    *prometheus.CounterVec
	OutboxEvents       *prometheus.CounterVec
	HTTPRequests       *prometheus.CounterVec
	HTTPDuration       *prometheus.HistogramVec
	HTTPPanics         *prometheus.CounterVec
	// AdminActions/DMDeliveries cover the DM admin surface: what managers
	// do, and whether the confirmation requests aimed at them actually
	// arrive. Without these, "the bot never told me" has no answer.
	Navigation   *prometheus.CounterVec
	AdminActions *prometheus.CounterVec
	DMDeliveries *prometheus.CounterVec
	// The three below answer "is this thing still working" rather than
	// "what did it do": how long ago each scheduled job last finished a
	// run, how far behind Telegram's own delivery queue is, and how many
	// messages have been given up on. Each covers a failure that is
	// otherwise completely silent — a job that stopped being scheduled, a
	// webhook Telegram can no longer reach, a message nobody will ever
	// receive.
	JobLastRun   *prometheus.GaugeVec
	WebhookState *prometheus.GaugeVec
	DeadLetters  *prometheus.GaugeVec
	// Suggestions counts what the Ideas channel did with each incoming
	// message, by outcome — the one place a flood is visible as a shape
	// rather than as individual log lines.
	Suggestions *prometheus.CounterVec
	// HostUsage is the machine itself: memory, disk and load. Everything
	// else here measures this bot's work, and none of it notices the
	// failure that stops all of it at once.
	HostUsage *prometheus.GaugeVec
}

// RecordAdminAction and RecordDMDelivery implement telegram.AdminMetrics.
// Navigation never labels a raw callback, user, URL or group.
func (m *Metrics) RecordNavigation(surface, section, result string) {
	switch surface {
	case "private", "group", "miniapp", "link":
	default:
		return
	}
	switch section {
	case "reminder", "day", "insights", "achievements", "settings", "results", "bets", "player", "stats", "schedule", "events", "odds", "menu", "notify", "hub", "manage", "survey", "miniapp", "help", "invite", "active", "chats", "history", "playoffs", "dashboard", "admin", "segments", "election", "awards",
		"season", "duel", "team", "duels", "league", "weekly", "progress", "records", "favorites", "comparison":
	default:
		section = "other"
	}
	switch result {
	case "ok", "error", "denied", "invalid", "unauthenticated":
	default:
		result = "error"
	}
	m.Navigation.WithLabelValues(surface, section, result).Inc()
}

func (m *Metrics) RecordAdminAction(action, result string) {
	m.AdminActions.WithLabelValues(action, result).Inc()
}

func (m *Metrics) RecordDMDelivery(result string) {
	m.DMDeliveries.WithLabelValues(result).Inc()
}

func NewMetrics(registry *prometheus.Registry) *Metrics {
	m := &Metrics{
		BusinessCalls:      prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bot_business_operations_total", Help: "Business operation outcomes; counts calls, not unique entities."}, []string{"operation", "result"}),
		BusinessDuration:   prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "bot_business_operation_duration_seconds", Help: "Business operation elapsed time."}, []string{"operation"}),
		BusinessItems:      prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bot_business_items_total", Help: "Items successfully handled, including partial operations."}, []string{"operation"}),
		RankingOutcomes:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "ranking_sync_outcomes_total", Help: "Ranking gate, remote run and import outcomes."}, []string{"source", "result"}),
		RankingItems:       prometheus.NewCounterVec(prometheus.CounterOpts{Name: "ranking_sync_teams_total", Help: "Ranking teams processed; matched can include failed writes."}, []string{"source", "result"}),
		RankingLastSuccess: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "ranking_sync_last_success_timestamp_seconds", Help: "Successful imports during this process lifetime."}, []string{"source"}),
		OddsFetch:          prometheus.NewCounterVec(prometheus.CounterOpts{Name: "odds_fetches_total", Help: "Odds cache, quota and remote fetch outcomes."}, []string{"result"}),
		JobRuns:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "scheduled_job_runs_total", Help: "Callback completions; returned does not imply business success."}, []string{"job", "result"}),
		JobRunning:         prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "scheduled_job_running", Help: "Currently running callbacks."}, []string{"job"}),
		JobDuration:        prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "scheduled_job_duration_seconds", Help: "Callback runtime.", Buckets: []float64{.1, 1, 5, 15, 30, 60, 120, 300, 600}}, []string{"job"}),
		ClientRequests:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "external_http_requests_total", Help: "Actual HTTP attempts by bounded provider and outcome."}, []string{"provider", "result"}),
		ClientDuration:     prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "external_http_response_headers_seconds", Help: "HTTP time until response headers or transport error.", Buckets: prometheus.DefBuckets}, []string{"provider"}),
		OddsPreparation:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "prediction_odds_preparations_total", Help: "Odds eligibility decisions before publishing a poll."}, []string{"result"}),
		HTTPInflight:       prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "http_requests_in_flight", Help: "Requests currently being handled."}, []string{"route"}),
		SyncRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "competition_sync_runs_total", Help: "Scheduled sync job runs.",
		}, []string{"operation", "result"}),
		// Histogram, not Summary: a Summary's quantiles are computed
		// per-process and can't be aggregated across instances in
		// Prometheus, whereas a histogram's bucket counts can (and
		// ProviderLatency right below already uses one — this keeps both
		// consistent).
		SyncEntities: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "competition_sync_entities", Help: "Entities synchronized per run.",
			Buckets: []float64{0, 1, 2, 5, 10, 25, 50, 100, 250, 500},
		}, []string{"type"}),
		ProviderCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "competition_provider_calls_total", Help: "Competition provider calls.",
		}, []string{"provider", "operation", "result"}),
		ProviderLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "competition_provider_latency_seconds", Help: "Competition provider call latency.",
		}, []string{"provider", "operation", "result"}),
		PredictionPolls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "prediction_polls_total", Help: "Prediction poll lifecycle events.",
		}, []string{"action"}),
		OutboxEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "outbox_events_total", Help: "Outbox events by result.",
		}, []string{"result", "type"}),
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total", Help: "HTTP requests handled, by route/method/status.",
		}, []string{"route", "method", "status"}),
		HTTPDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "http_request_duration_seconds", Help: "HTTP request latency, by route/method.",
		}, []string{"route", "method"}),
		HTTPPanics: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_panics_recovered_total", Help: "Panics recovered from an HTTP handler, by route.",
		}, []string{"route"}),
		Navigation: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "bot_navigation_total", Help: "Telegram taps, bot links and Mini App reads or menu actions by fixed section and outcome."}, []string{"surface", "section", "result"}),
		AdminActions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "admin_actions_total", Help: "Admin actions attempted, by action and outcome.",
		}, []string{"action", "result"}),
		DMDeliveries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "dm_deliveries_total", Help: "Private messages the bot tried to deliver, by outcome.",
		}, []string{"result"}),
	}
	m.JobLastRun = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "scheduled_job_last_run_timestamp_seconds", Help: "Unix time each scheduled job last finished a run.",
	}, []string{"job"})
	m.WebhookState = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "telegram_webhook_state", Help: "Telegram webhook health: pending updates, and 1/0 for whether Telegram reports an error.",
	}, []string{"metric"})
	m.DeadLetters = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "outbox_dead_letters", Help: "Undelivered outbox messages that have exhausted their retries, by event type.",
	}, []string{"event_type"})
	m.Suggestions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "feature_suggestions_total", Help: "Incoming feature suggestions, by outcome.",
	}, []string{"outcome"})
	m.HostUsage = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "host_resource_usage_ratio", Help: "Machine resource usage as a fraction (memory, disk, load per CPU).",
	}, []string{"resource"})
	registry.MustRegister(m.JobLastRun, m.WebhookState, m.DeadLetters, m.Suggestions, m.HostUsage)
	registry.MustRegister(m.SyncRuns, m.SyncEntities, m.ProviderCalls, m.ProviderLatency, m.PredictionPolls, m.OutboxEvents,
		m.HTTPRequests, m.HTTPDuration, m.HTTPPanics, m.AdminActions, m.DMDeliveries, m.Navigation)
	registry.MustRegister(m.BusinessCalls, m.BusinessDuration, m.BusinessItems, m.RankingOutcomes, m.RankingItems, m.RankingLastSuccess, m.OddsFetch, m.JobRuns, m.JobRunning, m.JobDuration, m.ClientRequests, m.ClientDuration, m.OddsPreparation, m.HTTPInflight)
	m.initAlertCounters()
	return m
}

// RecordJobRun timestamps a scheduled job's completed run. An alert on
// "this gauge stopped moving" catches a job that is no longer being
// scheduled at all, which no counter can express: a counter that stops
// increasing looks exactly like a counter with nothing to count.
func (m *Metrics) RecordJobRun(job string, at time.Time) {
	m.JobLastRun.WithLabelValues(job).Set(float64(at.Unix()))
}

// RecordCall implements ProviderMetrics for CompetitionProviderGateway.
func (m *Metrics) RecordCall(provider, operation, result string, duration time.Duration) {
	m.ProviderCalls.WithLabelValues(provider, operation, result).Inc()
	m.ProviderLatency.WithLabelValues(provider, operation, result).Observe(duration.Seconds())
}

func (m *Metrics) RecordOddsFetch(result string) {
	switch result {
	case "error", "cache_hit", "cache_invalid", "quota_exhausted", "fetched":
	default:
		result = "other"
	}
	m.OddsFetch.WithLabelValues(result).Inc()
}

func (m *Metrics) RecordBusiness(operation, result string, duration time.Duration, items int) {
	switch operation {
	case "roster_store", "poll_ensure", "early_vote_replay", "poll_repair", "vote", "poll_close_due", "poll_close_match", "poll_reschedule", "settlement", "completion", "follow_delivery",
		"match_refresh_extra", "match_snapshot_fetch", "match_snapshot_apply", "poll_deadline_lock", "match_snapshot_lock", "settlement_repair", "settlement_retry", "settlement_lock", "result_acknowledgement":
	default:
		operation = "other"
	}
	switch result {
	case "success", "error", "timeout", "partial", "created", "reused", "accepted", "withdrawn", "buffered", "deferred", "stale_update", "unconfirmed", "unknown_poll", "closed", "invalid_option", "unchanged", "skipped", "disabled", "lock_busy", "deadline", "aged", "empty":
	default:
		result = "other"
	}
	m.BusinessCalls.WithLabelValues(operation, result).Inc()
	m.BusinessDuration.WithLabelValues(operation).Observe(duration.Seconds())
	if items > 0 {
		m.BusinessItems.WithLabelValues(operation).Add(float64(items))
	}
}
