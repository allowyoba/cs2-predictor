# Observability

`/metrics` uses Prometheus text exposition on the bot HTTP listener. Caddy deliberately does not publish it. Scrape through a private network or authenticated tunnel; do not open the endpoint to the internet. Configure a 30-second scrape interval and job label `cs2predictor`, and load `monitoring/alerts.yml` in Prometheus. Alert delivery and scraping infrastructure must be configured by the operator; these files do not deploy it.

## Exported signals

| Signal | Metrics | Interpretation |
|---|---|---|
| Runtime | `go_*`, `process_*` | GC, goroutines, memory, process CPU and descriptors |
| HTTP handlers | `http_requests_total`, `http_request_duration_seconds`, `http_requests_in_flight`, `http_panics_recovered_total` | Fixed route labels; webhook rate-limit rejections included; unknown methods grouped as OTHER |
| HTTP providers | `external_http_requests_total`, `external_http_response_headers_seconds` | Every attempt on the shared client; response-header latency excludes body download/decoding; errors, 429, 4xx and 5xx distinguished |
| SQL | `database_queries_total`, `database_query_duration_seconds` | PGX query operations and outcomes, including row consumption; no SQL, arguments or error text |
| Pool | `database_pool_*` | Capacity, current utilization, waits and canceled acquisitions; read directly from pool statistics |
| Scheduler | `scheduled_job_runs_total`, `scheduled_job_duration_seconds`, `scheduled_job_running`, `scheduled_job_last_run_timestamp_seconds` | Callback duration, concurrency, returned/canceled/timeout/panic; **returned does not mean business success** |
| Odds eligibility | `prediction_odds_preparations_total` | ready, waiting, pending, disabled, unconfigured, event_missing, incomplete, provider_error, error |
| Odds retrieval | `odds_fetches_total` | cache_hit, cache_invalid, fetched, quota_exhausted, error; cache hits consume no requests |
| Cached domain state | `bot_database_state` | Due/deferred/exhausted messages, oldest due message age, priced polls, enabled event/chat pairs, UTC daily/monthly OddsPapi attempts |
| Snapshot health | `bot_database_sampler_up`, `bot_database_sampler_last_success_timestamp_seconds` | 60-second background sampling, 10-second timeout, previous values retained on failure |
| Business operations | `bot_business_operations_total`, `bot_business_operation_duration_seconds`, `bot_business_items_total` | Poll creation/reuse, accepted/ignored/withdrawn votes, closing/rescheduling, settlement, completion, follow delivery and roster writes; item counts represent handled operations, not unique users |
| Ranking import | `ranking_sync_outcomes_total`, `ranking_sync_teams_total`, `ranking_sync_last_success_timestamp_seconds` | Gate skips, remote pending state, failures, imported/matched/unmatched team volumes and in-process successful import time |
| Existing business signals | `competition_*`, `prediction_polls_total`, `outbox_events_total`, `admin_actions_total`, `dm_deliveries_total`, `telegram_webhook_state`, `outbox_dead_letters`, `feature_suggestions_total`, `host_resource_usage_ratio` | Existing provider, poll lifecycle, delivery, admin and host instrumentation remains available |

Provider labels are a finite host allowlist; unknown hosts become `other`. Neither Telegram token paths nor OddsPapi query keys are exported. New SQL labels are finite statement classes. No per-chat, user, player, fixture, team or match labels are added. Job and route labels come from fixed application wiring. Existing legacy vectors retain their established labels.

The domain sampler performs one SQL statement for a consistent snapshot. Scrapes never execute SQL. `odds_priced_polls` and enabled event/chat pairs are cumulative retained data, not current-tournament coverage. Budget counts are local reserved attempts, not provider billing. Oldest due message age excludes intentionally deferred deliveries (including quiet hours). No score, balance or secret is exported.

## Investigation

- Database snapshot stale: check database connectivity and migration version, SQL error rate and pool saturation. Do not treat retained domain gauges as current until sampling recovers.
- Delivery backlog/dead letters: inspect “Система → Недоставленные сообщения”, then logs for the failure reason. Resolve permanent recipient refusal before replaying. `outbox_dead_letters` now clears vanished groups on a successful refresh.
- Odds missing: compare eligibility outcomes with cache/fetch outcomes and provider HTTP failures. `incomplete` is an intentional ordinary-scoring fallback. `quota_exhausted` means the local safety budget prevented a call; never bypass it blindly.
- Provider errors: correlate provider attempt results with existing logical provider-call metrics. HTTP 200 alone does not prove a valid payload or a successful import.
- Jobs: check running, runtime and completion timestamp together. Add cadence-specific heartbeat alerts only for jobs enabled in that deployment. Daily/weekly gate skips are expected; do not alert on a daily provider freshness threshold for weekly feeds.

Example queries:

```promql
histogram_quantile(0.95, sum by (le, job) (rate(scheduled_job_duration_seconds_bucket[30m])))
sum by (result) (increase(prediction_odds_preparations_total[24h]))
rate(database_pool_acquire_wait_seconds_total[5m])
sum by (provider, result) (increase(external_http_requests_total[1h]))
```

Metrics cannot guarantee detection of every semantic error. In particular, a callback can log and recover an error while returning normally; use existing business/provider outcomes alongside scheduler signals. This implementation does not add distributed tracing, per-subscription delivery tracing, ranking freshness SLOs or automatic monitoring deployment. End-to-end alert delivery must be tested in the target monitoring environment.
