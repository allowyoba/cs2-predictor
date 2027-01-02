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
| Cached domain state | `bot_database_state` | Due/deferred/exhausted messages, oldest due message age, pending match settlements and their oldest age, overdue settings surveys, priced polls, enabled event/chat pairs, UTC daily/monthly OddsPapi attempts |
| Snapshot health | `bot_database_sampler_up`, `bot_database_sampler_last_success_timestamp_seconds` | 60-second background sampling, 45-second timeout, previous values retained on failure |
| Business operations | `bot_business_operations_total`, `bot_business_operation_duration_seconds`, `bot_business_items_total` | Poll creation/reuse, accepted/ignored/withdrawn votes, closing/rescheduling, settlement, completion, follow delivery and roster writes; item counts represent handled operations, not unique users |
| Match snapshot | Business metrics with operation `match_snapshot_fetch` or `match_snapshot_apply` | Measure provider fetch and local processing separately. Item totals count matches fetched and matches processed successfully. Compare `partial` and `timeout` outcomes when investigating a slow run. |
| Ranking import | `ranking_sync_outcomes_total`, `ranking_sync_teams_total`, `ranking_sync_last_success_timestamp_seconds` | Gate skips, remote pending state, failures, imported/matched/unmatched team volumes and in-process successful import time |
| Existing business signals | `competition_*`, `prediction_polls_total`, `outbox_events_total`, `admin_actions_total`, `dm_deliveries_total`, `telegram_webhook_state`, `outbox_dead_letters`, `feature_suggestions_total`, `host_resource_usage_ratio` | Existing provider, poll lifecycle, delivery, admin and host instrumentation remains available |

Provider labels are a finite host allowlist; unknown hosts become `other`. Neither Telegram token paths nor OddsPapi query keys are exported. New SQL labels are finite statement classes. No per-chat, user, player, fixture, team or match labels are added. Job and route labels come from fixed application wiring. Existing legacy vectors retain their established labels.

The domain sampler performs one SQL statement for a consistent snapshot. Scrapes never execute SQL. `odds_priced_polls` and enabled event/chat pairs are cumulative retained data, not current-tournament coverage. Budget counts are local reserved attempts, not provider billing. Oldest due message age excludes intentionally deferred deliveries (including quiet hours). No score, balance or secret is exported.

## First failures and restarts

The bot exposes zero counters for each enabled job's timeout, the poll deadline
lock timeout, exhausted odds quota and each fixed HTTP provider and outcome.
A zero timeout count says nothing about whether a job has run. Check its last
completion time separately. With the default Prometheus scrape settings the
scheduler's `job` label becomes `exported_job` and `job` names the scrape target.

An incident can precede the first scrape. During the first ten minutes of a
process (thirty for odds quota), the single-event alerts also check the current
counter. The HTTP recording rule uses totals since process start for the first
ten minutes, then switches to the rolling increase. The alert still requires
at least ten attempts and over 20% failures for five minutes. Keep
`process_start_time_seconds` and the same `job` and `instance` labels on each
target. Without the start time the rules rely on observed increases. A process
that exits between scrapes can still lose events.

Run `make test-alerts` with `promtool` on PATH. Reload the complete rule group
in the private monitoring environment after an update. Check that the recording
rule and all alerts evaluate successfully, then verify firing and recovery
through the intended receiver. The local rule tests send no notifications.

## PostgreSQL failure attribution

Inspect `database_failures_total` grouped by workload, stage, cause and
pool. Use raw counters after a restart. Series appear on the first failure,
so an increase over a short scrape window can miss the first event.
Job labels come from scheduler registrations. One-time tasks use
cache-hltv, cache-valve-apify, search-key-backfill or release-announcement. HTTP requests are grouped
as health_ready, telegram_webhook, miniapp or http. Unattributed calls use
other. Neither SQL nor paths, arguments or error messages become labels.

- `before_acquire` means the context was already done on entry. Look for
  work continuing after a deadline, including cleanup and batch loops.
- `acquire` means pgx failed while obtaining a connection. Pool state is
  sampled at return only. Compare full, connecting, idle and spare against
  acquired connections, configured capacity and wait time. A snapshot
  alone cannot prove saturation throughout the wait.
- `query` counts failed traced queries. Inspect stage and cause alongside
  operation counters. Unchecked means the pool was not sampled.
- Deadline and canceled are classified by the returned error. Other
  failures use error. Pool cancellation statistics track the underlying
  pool and can differ from pgx failures, including connection setup.
  Neither counter measures lost votes. Verify the inbox, revisions,
  deadlines and settlement health before intervention.

## Match write contention

Compare `bot_business_operation_duration_seconds` for `match_snapshot_lock`, `poll_deadline_lock`
and `settlement_lock`. They measure time until the shared write lock is acquired or the wait ends.
A settlement pass waits at most 750 ms on the first attempt. Later attempts yield immediately.
A deadline response waits only up to the poll deadline and is applied only if its version, schedule
and open poll still match. HTTP calls run outside the write lock.

Use `bot_business_operations_total` with operation `settlement_retry` to separate `empty`, `deadline`,
`aged`, `success` and `error`. Inside the 20-second deadline window only one already closed match
waiting at least a minute can advance per pass. The one-second budget bounds that retry. An interrupted
claim retains the existing lease and can be retried after expiry. Any newer result or vote invalidates
the old generation. Inspect the age and volume of pending settlements alongside the lock histogram.

## Match refresh and provider capacity

The default scheduler checks subscribed events on three time scales.

- Every 45 seconds, check events with an unsettled published poll from five minutes before
  a scheduled start. Stop the extra checks after six hours without a start or twelve
  hours of live play. When the provider marks a match finished before reporting
  both scores, continue extra checks for up to 15 minutes after the finish. A
  provider cooldown or 600 regular reservations across the installation in
  the last hour pauses extra batches. They also pause when the observed
  allowance reaches the reserve of 200 regular calls plus unused deadline slots. Every actual request still passes the shared
  reservation check, including the dedicated deadline pool.
- Every three minutes, refresh upcoming events inside 90 minutes of kickoff, live events,
  incomplete snapshots and retries. A published poll awaiting both scores keeps
  even a finished event in the regular pass for 30 minutes after the finish.
  Both windows use the last match update if no finish time is available. The bot
  stops these checks once it records the score or settlement, or cancels the poll.
  Older unfinished matches in events reported as over move to the full pass after a day.
- Every 30 minutes, check all subscribed events for changes, including corrected scores.
  Intervals are fixed delays after work completes. Check job duration when investigating lag.

A missing, null, negative or contradictory team score leaves the match
unscored. The same applies when the score cannot end a series of the reported
format. A repeated incomplete report for the same match, format and opponents
retains a previously confirmed final score and its maps. An explicit forfeit
or cancellation still follows its own handling.

The `match_refresh_extra` business operation records selection attempts and event counts.
A `skipped` outcome indicates budget pressure and `empty` means no extra fetch was needed.
Use `external_http_requests_total` for actual requests. A batch can span several events or pages.
`bot_database_state` reports account-wide regular and deadline counts over a rolling
hour under `pandascore_regular_peak_1h` and `pandascore_deadline_peak_1h`. No token labels are exposed.

Migration 179 attaches positive X-Rate-Limit-Remaining values to the original
request. The gauge `pandascore_observed_remaining_1h` gives the lowest
reported value after subtracting later reservations and earlier requests
that were outstanding at reservation time. This conservative bound expires
with the original request after an hour. A value of -1 means no positive observation in this window. This
estimate does not include separate cooldowns. Zero responses and HTTP 429
set a shared cooldown using Retry-After or an hour by default. Local ceilings
of 800 regular and 100 deadline calls still apply. The remaining deadline
slots are reserved before accepting regular work. One database represents
one PandaScore account, including during credential rotation. Retain the
migration on rollback and stop old collectors before switching writers.

For daily usage across all tokens, read these gauges on the private metrics listener.

| Reservations | Current UTC day | Previous UTC day |
| --- | --- | --- |
| Regular | `pandascore_regular_reserved_today` | `pandascore_regular_reserved_yesterday` |
| Deadline checks | `pandascore_deadline_reserved_today` | `pandascore_deadline_reserved_yesterday` |

PostgreSQL records each accepted reservation once in the same transaction as the
rolling limit. A quota refusal or active cooldown adds nothing. An HTTP failure
after reservation still consumes a slot. Use `external_http_requests_total` for
HTTP attempts. The daily totals survive restarts and the expiry of hourly records.
Each day has at most two rows without token or chat identifiers. The existing
budget cleanup keeps the current and previous UTC months.

The first deployment day and days with an older replica or rollback have partial
coverage. Missing rows read as zero. Check the release window and sampler health
before treating zero as a full day without requests. For comparisons across days,
select the recorded UTC dates from the same table.

```sql
SELECT day, provider, attempts
FROM provider_request_budget
WHERE provider IN ('PANDASCORE_REGULAR', 'PANDASCORE_DEADLINE')
ORDER BY day DESC, provider;
```

`result_detection_p95_seconds_24h` measures the gap between the provider's end time and
the first recorded score for a match with an initial settlement. Each match counts once.
Missing or future end times, future observations and scores observed after a settlement
are excluded. A later provider update can replace the original observation time. Check `result_detection_samples_24h` before
interpreting this value. This includes provider lag. The separate delivery metric starts
when the score is recorded and ends at the first Telegram receipt for that poll.
Only non-discarded result events matching the original chat and poll message qualify.
The score must be observed by settlement time and the receipt must fall between
event creation and the sample time.

Use `result_delivery_samples_24h`, `result_delivery_samples_7d` and
`result_delivery_samples_30d` with the corresponding
`result_delivery_p95_seconds_<window>` gauges. The window uses the initial
queue time. Each closed poll counts once, excluding revisions and pending
recounts. A zero sample count means no measurement. Before deleting published
events by age or row cap, retention links matching receipts to the poll and
queue time in the same transaction. The link adds no message text or chat
or participant identifiers. Receipt expiry stays unchanged. Previously
deleted queue entries cannot be reconstructed from unlinked receipts.

## Result delivery

The private root operator view and the database gauges use the same one-minute sample.
A failed read or a sample older than three minutes hides the numbers in Telegram.
A dash indicates no eligible latency samples. The on-time share only covers published,
non-cancelled polls. Check missing polls separately. A delivery receipt records Telegram
acceptance. It cannot establish that a participant opened a message.

The `result_delivery_` states count active groups' closed polls with an outbox event.
`ready` is due, `held` has a recipient hold, `retry` has a delayed attempt after a failure,
and `deferred` is a scheduled wait with no failed attempts, including quiet hours.
`uncertain` covers exhausted events without a receipt and retained events marked published
in the last 24 hours without a receipt. Inspect the original topic before any manual replay.
Discarded or superseded events are excluded.

`confirmed_pending` tracks a receipt before the queue has recorded success. Every minute,
the bot checks up to 32 receipts older than one minute. It matches the chat, original poll
message and outbox event, then records success and schedules the idempotent unpin in one
transaction. It never sends a result during this sweep. Check `result_acknowledgement`
business metrics if the backlog persists. The group review list also shows unresolved teams,
missing scores and archived matches without results. It requires fresh management access
and contains no participant names or votes.

### Vote integrity

The private delivery view and `bot_database_state` compare settled votes with
the latest accepted revision strictly before the earlier of the poll deadline
and actual start. Each update keeps its first receipt time for this cutoff.
Among eligible updates, the last revision accepted under the poll lock wins.
This preserves Telegram's update order across retries, even when requests
arrive out of order. A withdrawal cancels the preceding choice. Coverage is limited
to closed bot-managed polls for finished matches settled within 30 days.
Pending jobs, recounts and buffered updates defer the comparison.

| State | Meaning |
| --- | --- |
| `vote_expected_30d` | Active choices in the revision history at the cutoff |
| `vote_missing_30d` | Expected choices absent from the votes used for scoring |
| `vote_mismatch_30d` | Stored choices with a different option or timestamp, or no valid revision |
| `award_inconsistent_30d` | Missing or incorrect awards against the poll’s scoring mode, result and team order, including outcome and distance points |
| `early_vote_overdue` | Telegram updates buffered for over five minutes, including unbound polls |

Exact-score checks use the confirmed team order and skip unknown pairs. The database enforces a corresponding vote and at most one award per poll and player. A wrong prediction
can legitimately have no award. These counts cannot detect an update Telegram
never delivered. Check webhook health and the sample size before drawing
conclusions. If an alert fires, inspect the cutoff, withdrawals and recount
queue before considering a repair. Sampling never changes votes or scores.

## Player activity

The private system menu for root operators and the internal `bot_activity{window,measure}`
gauges use one read every 15 minutes. Check `bot_activity_sampler_up` and
`bot_activity_last_success_timestamp_seconds`. A failed read preserves the previous
snapshot. The menu hides a snapshot older than one hour.

- For `1d`, `7d` and `30d`, the current UTC day is included. Each remaining vote in
  an open or closed match poll is one prediction at its latest accepted timestamp.
  A changed pick replaces its earlier version. Withdrawals and cancelled polls are excluded.
- `players` counts distinct voters across the installation. `first_players` counts
  those with their earliest retained prediction inside the window.
  `predictions_per_player` divides `predictions` by `players`. It is zero for an empty
  window. `settled_predictions` over `closed_predictions` measures settlement coverage.
- For D1, D7 and D30, `retention_eligible` counts players whose first retained prediction
  falls in the latest 30 UTC start dates with a fully observed return day. A prediction
  on exactly that offset adds one to `retention_returned`. An empty denominator has no rate.
- `notifications_on` and `notifications_off` count actual changes of personal switches
  since migration 0139. Each day stores two totals, without individual activity records.
- For `24h`, `reminders_sent` counts published reminders still in the delivery queue
  history for valid polls. `reminders_answered` counts those with a later retained
  vote by the recipient before closing. These values measure association only.
- `bot_navigation_total{surface,section,result}` counts Telegram button taps in
  `private` or `group`, recognized `/start` links in `link` and selected API reads
  and menu actions in `miniapp`. A Mini App menu POST counts once even when it uses
  a Telegram handler. The profile probe `GET /me/admin?view=entry` only contributes
  to HTTP metrics. Other reads include refreshes, prefetches and retries.
- `ok` means the handler completed. `denied` includes a visible refusal or an empty
  administrative menu after a failed access check, even with HTTP 200. `invalid`
  includes expired actions and malformed requests. `error` covers service failures.
  `unauthenticated` covers HTTP 401, including unsigned diagnostics. Only fixed labels
  reach the counters. Names, links, IDs, choices and raw payloads are excluded.
  Mini App request errors log the operation and Go error type. A panic after the response
  starts records a navigation error even if the HTTP status has already been sent.
- To measure unsuccessful Telegram transitions, divide the increase for
  `result=~"denied|invalid|error"` by all results over the same period and set of
  surfaces. Report the sample size. An empty denominator has no rate. Separate
  Mini App reads from explicit menu actions and exclude unsigned requests from
  signed activity. A tap on a native URL produces no callback. A recognized
  bot link counts when Telegram delivers the start command. The explicit
  **My day** button in a reminder uses `surface="private",section="reminder"`.

### Menu cleanup

`menu_oldest_age_seconds` measures time since creation across tracked private and group
menus. Opening another section does not reset that clock. The worker checks up to 100
menus every 10 minutes after they reach 47 hours. The warning starts above 47 hours
30 minutes and must persist for five minutes. Check the worker and retry timestamps
if the age keeps rising. Telegram [limits deletion](https://core.telegram.org/bots/api#deletemessage)
to messages under 48 hours old. After that, a rejected text edit on a card can
fall back to [removing the keyboard](https://core.telegram.org/bots/api#editmessagereplymarkup).
A rate limit or transport failure leaves the tracked menu for a later attempt.

### Telegram membership checks

`getChatMember` and `getChatAdministrators` use the bot's global request limit.
The chat's [message budget](https://core.telegram.org/bots/faq) stays available
for polls, images and other deliveries while people open menus. Both lookups
still respect Telegram's `retry_after`. Permissions are checked again on actions.

## Investigation

The bot and the retired team-order repair log fixed operation names, aggregate
counts and bounded error categories. The repair reports the dry-run flag,
checked and matching records, affected events and resettled polls. Use a
database copy to review individual records. Keep operator previews and exported
training data out of shared logs.

The release image check reports a failed stage and an error category. It
keeps Docker commands, child output, container logs and response bodies out
of CI logs. Reproduce the failing stage with the same image revisions and
isolated fixtures before investigating private diagnostics.

- Database snapshot stale: check database connectivity and migration version, SQL error rate and pool saturation. Do not treat retained domain gauges as current until sampling recovers.
- Match settlement backlog: compare `settlement_pending` and `settlement_oldest_age_seconds` with settlement operation errors and `retry-match-settlements` logs. Age tracks the first enqueue and continues through retry delays. For rows already queued at migration time, age starts when the migration runs.
- Delivery backlog/dead letters: inspect “Система → Недоставленные сообщения”, then logs for the failure reason. Resolve permanent recipient refusal before replaying. `outbox_dead_letters` now clears vanished groups on a successful refresh.
- Odds missing: compare eligibility outcomes with cache/fetch outcomes and provider HTTP failures. `incomplete` is an intentional ordinary-scoring fallback. `quota_exhausted` means the local safety budget prevented a call; never bypass it blindly.
- Provider errors: correlate provider attempt results with existing logical provider-call metrics. HTTP 200 alone does not prove a valid payload or a successful import.
- Jobs: check running, runtime and completion timestamp together. Add cadence-specific heartbeat alerts only for jobs enabled in that deployment. Daily/weekly gate skips are expected; do not alert on a daily provider freshness threshold for weekly feeds.

Example queries:

```promql
histogram_quantile(0.95, sum by (le, job, instance, exported_job) (rate(scheduled_job_duration_seconds_bucket[30m])))
sum by (result) (increase(prediction_odds_preparations_total[24h]))
rate(database_pool_acquire_wait_seconds_total[5m])
sum by (provider, result) (increase(external_http_requests_total[1h]))
```

Metrics cannot guarantee detection of every semantic error. In particular, a callback can log and recover an error while returning normally; use existing business/provider outcomes alongside scheduler signals. This implementation does not add distributed tracing, per-subscription delivery tracing, ranking freshness SLOs or automatic monitoring deployment. End-to-end alert delivery must be tested in the target monitoring environment.


## Settings surveys

Check `telegram_webhook_state{metric="missing_poll_updates"}` first. The watchdog
flags an explicit filter that excludes `poll` or `poll_answer`. Re-register the
webhook using the trusted workflow, preserving pending updates. A healthy queue
alone cannot confirm receipt of both update types.

Telegram's [local timer](https://github.com/tdlib/td/blob/efc8bd090f5e26358dab9019714202c79ce5723e/td/telegram/PollManager.cpp#L1865-L1889)
can mark a poll as closed without generating a bot update. A server update can
still arrive. New settings polls schedule one `telegram.settings-survey-check`
in the same write as registration. It is due two minutes after the native
24-hour deadline. Existing polls receive no backfill. The check skips completed,
inactive, redirected or mismatched destinations and expires one day after closing.

On a missing result, [editMessageReplyMarkup](https://core.telegram.org/bots/api#editmessagereplymarkup)
adds a button that copies `/survey_result`. The edit sends no new message.
`recheckAt` records the attempt. The returned message must match the group,
topic, message, poll, question, mode and options. The poll must be anonymous,
closed and edited after the deadline, with a consistent positive tally. A
missing or zero tally in this response still needs a webhook or an admin reply.
If the check ends without a verified result, the bot records a single
`recheckIssue` against the matching attempt. This field is separate from
the webhook's `closureIssue`. The available reasons are listed below.

| Value | Meaning |
| --- | --- |
| `unavailable` | Telegram declined the message edit with a permanent error. |
| `mismatch` | The response could not be tied to the original message, poll, choices or voting mode. |
| `not_closed` | The response did not confirm a closed poll edited after the deadline. |
| `no_tally` | The voter count was absent or zero. The result remains unknown. |
| `totals` | The option totals were incomplete or inconsistent. |

Only the category is saved. The bot discards raw responses and unverified counts.
A rate limit or transient error leaves the attempt eligible for normal retries.
After five minutes the private admin history shows the reason and recovery
steps. A specific webhook rejection takes precedence. A confirmed result
removes the warning while preserving the diagnosis in the database.

The first verified result queues the summary. Once the receipt is stored, the
bot tries to replace the helper with a link to the summary or remove it in
basic groups. A failed button update must never replay the summary.

`PredictorSurveyOverdue` checks `bot_database_state{state="survey_overdue"}`.
The [sampler](../internal/adapter/postgres/database_metrics.go) counts surveys with no
`completed_at` whose numeric `closeDate` is more than five minutes in the past.
The [alert](../monitoring/alerts.yml) requires a positive count and
`bot_database_sampler_up == 1` for one minute. Check sampler freshness first.
Older rows without a numeric deadline are outside this metric.

The same deadline applies to `PredictorAnnualElectionOverdue` and
`bot_database_state{state="annual_election_overdue"}`. It counts published
Player of the Year ballots without a confirmed closure. Drafts, confirmed
rounds and completed elections are excluded. For new ballots, recording the
poll ID queues one `telegram.annual-election-check` for two minutes after
closing. It is valid for the original active destination until one day after
the deadline. A successful `stopPoll` can confirm a zero tally. After native
closure or an incomplete tally, a message edit can only confirm a positive
total with matching candidate letters and names. If confirmation is still
missing, an administrator can reply with `/survey_result` in the original
topic. The election worker finalizes the first confirmed tally and queues the
summary once. The existing worker still closes ballots published before the
migration.

`PredictorSurveySummaryOverdue` checks `survey_summary_overdue` after the results
have arrived. It counts closures received by webhook, message check or admin reply more
than five minutes ago with no recorded summary receipt. An initial delivery
deferred until later, such as a quiet-hours hold, is excluded until due. An
unsuccessful retry, discarded event or lost queue entry stays visible. Manually
restored archive rows are excluded. The bot stores the confirmation time and
the returned summary message ID with the poll. Use **Initial setup → Polls and
results** in a private admin session to check the original topic before taking
any action. An absent receipt alone cannot establish that sending failed.

### Unconfirmed survey sends

For initial setup, individual questions and settings summaries, the outbox records a
single attempt before calling Telegram. A definite refusal releases that attempt.
A rate limit defers the recipient. A lost response, gateway failure or receipt
write error can mean that the message is already visible. The job then appears
under undelivered messages as `survey_unconfirmed`. A restart checks for an
existing receipt first. Bulk replay skips outstanding attempts and preserves the
original question reservation.

Use **Initial setup → Polls and results → Review deliveries** in a private admin
session. Check the original group and topic at the time shown. If the bot's
message exists, reply to that message in Telegram with `/survey_result`. The
bot checks admin rights, author, group, topic, time and the original question,
answer options or full summary. Forwarded or ambiguous matches cannot serve as
receipts. If the job remains unresolved, keep it on hold until the original
message can be verified. Only when the message is definitely absent should an
admin select **Message is missing · retry**. The button becomes available five
minutes after the attempt and can release that attempt once. The initial poll
still needs its original requester's admin rights and the same locale and topic
when dispatched. Individual questions use the same job type. The requester must
still have permission to manage group settings. A question requested in a topic
stays there. A question using the group's default topic expires if that default
changes before delivery. A group row lock serializes confirmations for the same
topic and question. A fresh preview can start another round after the first poll
closes. Reusing the original confirmation cannot start another round.

Before rolling back to a build without these safeguards, check for unresolved
attempts. Do not bulk replay the old queue until those rows have been reconciled.

### Survey diagnostics

Use this read-only query to distinguish overdue surveys from records without a usable deadline.

```sql
SELECT
  count(*) FILTER (
    WHERE jsonb_typeof(payload->'closeDate') = 'number'
      AND payload->'closeDate' < to_jsonb(extract(epoch FROM now() - interval '5 minutes'))
  ) AS overdue,
  count(*) FILTER (
    WHERE jsonb_typeof(payload->'closeDate') IS DISTINCT FROM 'number'
  ) AS unknown_deadline
FROM settings_survey_poll
WHERE completed_at IS NULL;
```

1. **No poll in the chat.** For initial setup and individual questions, check `telegram.setup-survey`.
   A discarded request with no published poll frees that question for a new preview.
   Verify that the group is active, the requester still has the required rights
   and the topic and language match the preview. A failed membership lookup is retried.
   A queued question has no tracked poll until publication succeeds and the bot stores
   the Telegram response. Check the target topic and actual chat before retrying.
2. **Poll closed, results missing in the database.** Check receipt of the closed
   Telegram `poll` update, its poll ID and the number of options. A stored
   `openUpdateAt` confirms that the bot saw an update while the anonymous poll
   was open. Only the first observation time is kept. No open totals or voter
   identities are recorded. An absent marker does not establish a delivery failure.
   The handler checks option order, totals and the selection mode for polls
   that recorded it at publication. For an open record, a
   `closureIssue` of `totals` indicates missing or inconsistent voter counts.
   A value of `options` indicates different labels or order. A value of `mode`
   indicates an unexpected single- or multiple-choice setting. The bot stores
   the category and `rejectedAt` without copying the unverified votes. A later
   valid closure takes precedence. The rejection stays in the database for
   diagnostics. No marker means that no such rejection was recorded. An admin can reply
   `/survey_result` to the original closed poll. Check `countsSource` for
   `telegram_reply`, `telegram_update` or `telegram_edit` and `resultSentAt` for the stored delivery
   receipt. A missing update is not evidence of zero votes. If the process stops
   between Telegram accepting the message and recording the receipt, inspect
   the chat before replaying.
3. **Results stored, no summary in the chat.** Check `telegram.settings-survey-result`
   in the outbox and the original topic. Replaying a closed update skips completed rows.
   The summary stays in its original topic even if Telegram rejects the thread.
   For new closures, `totalVoters` counts participants. For multiple-choice polls
   this can be less than the sum of `counts`. Older polls may have no participant count.
   Verify delivery before retrying a failed message to avoid duplicate summaries.
4. **Summary delivered, settings unchanged.** This is expected. An administrator
   [applies the decision manually](../README.md#setting-up-a-group-by-vote).

## Tournament forecast coverage

Start with per-tournament counts. Match-level searches and forecasts are shared across chats. Poll-level snapshots and AI entries show which chat polls actually received that data. Use the opt-in settings when choosing the denominator.

```sql
SELECT e.name, e.id,
       count(DISTINCT m.id) AS finished_matches,
       count(DISTINCT os.poll_id) AS priced_polls,
       count(DISTINCT p.id) FILTER (WHERE op.state = 'FALLBACK') AS odds_fallback_polls,
       count(DISTINCT m.id) FILTER (WHERE s.checked_at IS NOT NULL) AS odds_searched_matches,
       count(DISTINCT m.id) FILTER (WHERE s.quote IS NOT NULL) AS odds_quoted_matches,
       count(DISTINCT f.match_id) AS ai_forecasts,
       count(DISTINCT x.poll_id) AS ai_enrolled_polls
FROM tournament_event e
JOIN esport_match m ON m.event_id = e.id AND m.status = 'FINISHED'
LEFT JOIN match_poll p ON p.match_id = m.id AND p.status <> 'CANCELLED'
LEFT JOIN poll_odds_policy op ON op.poll_id = p.id
LEFT JOIN poll_odds_snapshot os ON os.poll_id = p.id
LEFT JOIN match_odds_search s ON s.match_id = m.id
LEFT JOIN ai_prediction f ON f.match_id = m.id
LEFT JOIN ai_poll_entry x ON x.poll_id = p.id
GROUP BY e.name, e.id
ORDER BY max(m.scheduled_at) DESC NULLS LAST
LIMIT 30;
```

For a tournament with missing forecasts, group `ai_prediction_attempt` by
`status, error_code` and check which polls were open and delivered before
the prediction window ended. A saved prediction without an entry can indicate
that the chat had opted out, the poll closed, or the teams, format or score
options differed. For matches after migration 0094, join
`ai_prediction_opportunity` to see when the dispatcher first observed an
eligible match, selected it for processing, or was denied provider quota.
Eligible rows with a null `first_selected_at` were still in the queue and
never selected before the window closed. Selected rows with no attempt or
quota denial point to preparation or interruption before the request. A
missing opportunity alone does not distinguish an ineligible match from job
downtime.

For odds, compare `poll_odds_policy.state` with the latest
`match_odds_search.checked_at`, `search_window` and quote presence. That
table stores the latest search only. Join `match_odds_attempt` for 15-minute
rollups of unmatched or ambiguous fixtures, unavailable markets, exhausted
quota and provider deferrals. New reasons start with `scoring:` for the
competition or `market:` for optional market previews. Unprefixed historical
entries cannot reliably distinguish these paths. Compare market attempts
with `market_odds_search` and `poll_market_preview`. For new market attempts, `fixture_missing` means no scheduled
fixture for the game within 30 minutes. `fixture_teams_unmatched` means
that window contained other pairings. `fixture_schedule_mismatch` means
the same team names appeared only outside the window. None of these
outcomes confirms that a team alias is valid. A changed fixture can indicate a revised start,
tournament, status or team orientation. Count API usage separately in
`provider_request_budget` because matches can share one cached response.

```sql
SELECT g.code, m.series_kind, m.series_size, a.reason,
       count(DISTINCT a.match_id) AS fixtures, sum(a.attempts) AS attempts
FROM match_odds_attempt a
JOIN esport_match m ON m.id=a.match_id
JOIN tournament_event e ON e.id=m.event_id
JOIN game g ON g.id=e.game_id
WHERE a.last_at >= now() - interval '30 days'
GROUP BY 1,2,3,4 ORDER BY 1,2,3,4;
```

## Republish a saved tournament recap

Automatic tournament recaps use the `EVENT` aggregate. Once the bot has
recorded a successful send, the next correction looks up `event:<UUID>` in
`telegram_published_post` for the same chat and topic. No message ID is
inferred for an older post. A deleted or uneditable message can be replaced
after Telegram explicitly rejects the edit. The group must still allow
tournament recaps when a delayed job runs.

For a separate copy, use the deployed binary with
`replay-event-recap EVENT_UUID GROUP_CHAT_ID [OPERATION] [--preview]`.
The command reads the saved recap for an active group. Preview prints the
payload to standard output. Keep it out of shared logs. Reusing the same
operation for the same tournament and group queues at most one
`EVENT_REPLAY` job. This explicit request bypasses the automatic recap
preference and leaves the automatic message reference intact.

Check `outbox_event` and the receipt for its UUID before retrying.
Recording the reference and the receipt is atomic. An unfinished job retains
its receipt through cleanup, including while its retries are exhausted.
If Telegram accepted a send and the worker stopped before writing a receipt,
check the original topic before requesting another copy.


## Evaluate internal odds

The production quote source is `map-rating-v2`. The bot trains a separate
rating for CS2 and Dota 2 at the start of each UTC hour, using up to one year
of completed results available strictly before that hour. Each team needs
ten maps. The stored odds snapshot records the model version and training
cutoff. The optional CS2 preview uses the same rating.

The Mini App comparison uses the forecast saved for each poll. New internal
quotes retain the unrounded score probabilities, training cutoff and database
recording time. Earlier snapshots with no verified recording time are excluded
from probability metrics. A complete internal quote observed before the cutoff
can still identify a unique shortest price. External prices and AI confidence
never supply probabilities for this report.

The cutoff is the earlier of poll closing and actual kickoff. Both the AI
forecast and its group entry must predate it. Reversed team order is resolved
against the original poll. The comparison excludes pending recounts, missing
team anchors and incomplete settlements. It uses actual outcomes independent
of a chat's scoring policy. The outcome Brier score sums squared errors over
the outcomes. For reproducible comparisons, probabilities and implied market
weights are summed in series score order. Squared errors are summed in first
team, second team, draw order. Exact-score log loss is the negative natural logarithm of the
probability of the observed score. Tied favourites count towards both loss
metrics but have no point pick or calibration bin. Calibration uses 20-point
bands, inclusive at the lower end. A small sample flag appears below ten picks.

Training tracks when results and map scores were observed or corrected.
For historical results without observation timestamps, the audit uses the
recorded finish time or first settlement as a proxy. The replay fits only
on data available at the UTC hour containing T−15 minutes. Market prices
are held out of the model and preserved as an external benchmark.

Run a read-only audit for separate game and time slices. The command
returns aggregate metrics and skips database migrations.

```sh
bot audit-internal-odds 2026-09-01 2026-11-24 CS2
bot audit-internal-odds 2026-09-01 2026-11-24 DOTA2
```

The audit reports coverage by series format in `by_format`. Compare
`model_outcome_brier` and `market_outcome_brier` on the same `matched`
fixtures as exact-score log loss. Brier groups scores by winner or draw.
Each complete board is normalized by its sum of inverse prices. Missing
pairs yield null metrics. Both the audit and training export exclude
undated, post-cutoff and incomplete lines, including BO2 without a draw.
Use `--observed-only` for strict result availability.

For an offline CatBoost comparison, generate the training stream from an
approved database. Install CatBoost in a dedicated Python environment.

```sh
bot export-odds-training 2025-11-05 2026-11-01 > training.jsonl
python3 scripts/train-odds.py training.jsonl \
  --calibrate-from 2026-07-01 --test-from 2026-09-01 --model-out candidate.cbm
```

The export includes a separate estimate of form from the previous 90 days.
It computes each row's input features using the hourly cutoff from the audit. The script admits training and calibration labels only if they
were available before the next period's cutoff. Market prices are held out of
the features. The external archive in `match_market_quote_history` is retained for comparison. Review exact-score log loss, outcome Brier score and first-win
calibration on the full test period and the matched quotes subset. On that
subset all three models are scored on the same matches. The report counts
the cases in each comparison so missing markets are visible. It also reports
the paired log-loss difference with a date-clustered bootstrap interval.
Treat a comparison based on very few match dates as exploratory.
The fresh subset includes only quotes observed from T−60 through T−15
minutes. The full matched subset also includes earlier quotes.


### Prematch feature audit

Run `bot audit-prematch-features 2026-12-01 2026-12-22 CS2` on the deployed
schema. The CLI uses one read-only repeatable-read transaction. The end date
is exclusive in UTC. The report contains only aggregate counts, distinct
match dates and losses. It never publishes forecasts or calls providers.
Use `DOTA2` to select that game. The eligibility rules and hourly training
cutoff match `audit-internal-odds`. Each experiment compares its own paired
subset. An absent score means there were no usable pairs.

For polls prepared long before kickoff, run
`bot audit-prematch-features 2026-12-01 2026-12-22 CS2 --at-poll`.
Keep the flag last. Without a game the command uses CS2. The date range
still selects matches by kickoff. Each match contributes once, at the
earliest creation time of a qualifying poll across all chats. The poll
must have Telegram poll and message IDs, both participants in either order,
and no cancellation. Creation must precede the poll deadline, scheduled
start and any earlier actual start. A recorded publication must also fall
between creation (inclusive) and that deadline (exclusive).

Creation is a conservative estimate of when the bot prepared the poll.
It can precede retries and delivery. The report separates eligible rows
with and without a recorded publication time. It cannot prove a historical
delivery time or reproduce a quote seen by an individual.

The `at_poll_creation` section counts eligible matches by publication evidence,
distinct tournaments, matches with an unambiguous venue by creation, and
matches whose training hour was earlier than in the standard replay.
A comparison's `tournaments` field counts only tournaments with usable pairs.
No polls yields an empty cohort. A single tournament can span many days.
Do not compare the mean for all matches at T−15 with the mean for just the
published polls as if the difference measured the effect of timing.

In both modes the rating and previous results use the start of the forecast
hour as their exclusive cutoff. The target venue must already be known before
the selected forecast time. Ranks and venues of earlier matches keep their
own T−15 observation limits. Nothing in this audit reads individual votes.

The candidate keeps 80% of the usual map probability and adds 20% of a
single test signal. These are fixed exploratory weights. No parameters are
fitted to the evaluation window. Look for improvements in **both** losses
on independent dates before considering any production change.

`candidate_minus_baseline` reports the paired change in each loss and counts
UTC match days on which both improved. Negative deltas favour the candidate.
The 95% percentile intervals use 2,000 draws of entire UTC days with replacement.
All matches from a drawn day stay together. The mean is weighted by matches.
One day gives a mean only. Without pairs the comparison has no delta.
Intervals are exploratory. They do not account for repeated teams across days
or for choosing a signal after inspecting several candidates. Recheck a separate
time window and data availability at publication before changing live prices.

| Signal | Evidence available before T−15 | Incremental provider cost |
| --- | --- | --- |
| Opponent rankings | For each side, take the geometric mean of the published world ranks of opponents in the previous 90 days. The earlier match result must be known by the training cutoff. Each rank must already have been observed before that earlier match's T−15 and published at most 30 days earlier. With mean ranks A and B the first team's signal is B / (A + B). Valve, HLTV and OpenDota are evaluated separately. | No extra requests. The bot stores numeric changes and withdrawals from the ranking cache. Older, dated ranks from the saved AI context use the forecast recording time. |
| Tournament venue | Use the same model trained on matches of the same type with ten maps per side. The [match feed](https://developers.pandascore.co/reference/get_csgo_matches-1) supplies `tournament.type`. Store the first observation per match, stage and type. Exclude mixed tournaments, conflicting observations, missing types and changes of stage. | No extra requests. The observation shares the existing database batch. |
| Confirmed substitutions | Expected rosters and [tournament participants](https://developers.pandascore.co/reference/get_tournaments_tournamentidorslug_rosters) cannot verify a replacement in a particular match. No timestamped confirmation is stored. | No extra requests. A verified feed would be needed. |
| Player form | Team form and a current roster do not establish which players were starting at kickoff. [Player statistics](https://developers.pandascore.co/reference/get_csgo_players_playeridorslug_stats-1) require the Historical tier according to the [plan reference](https://developers.pandascore.co/docs/plan-reference). | No paid calls made. One player lookup per uncached player would still require dated lineups. |
| Map veto | The match schema limits `map_picks` to Valorant. Completed CS2 maps cannot establish the prior veto. | No extra requests. A timestamped CS2 feed would be needed. |

The `unrecorded` list marks sources without a confirmed pre-match record.
Their effects cannot be measured. Unverified supplier prices are omitted.
The test signals do not enter Telegram, Mini App odds or AI requests.

### Historical baseline and CatBoost comparison, November 2026

The read-only audit through November 24 UTC covered 669 finished CS2 matches.
The rating met its ten-map minimum for both teams in 125 matches and achieved
exact-score log loss of 1.377 versus 1.412 for a uniform distribution. Only
four test matches had comparable bookmaker prices, and none met the T−60 to
T−15 freshness criterion. At audit time the quote history held 13 observations
across nine matches.

The chronological CatBoost experiment used 24 matches for training, 34 for
calibration from October 15, and 67 for testing from November 1. On the same 67
matches, CatBoost scored 1.438 exact-score log loss and 0.494 outcome Brier loss.
The published rating scored 1.372 and 0.459 respectively. Lower is better for
both metrics. On the four available market matches the rating scored 1.125
exact-score log loss and the bookmaker scored 1.021 after margin removal.

The migration evaluation reran the chronological audit with the hourly
cutoff. On the predicted subset, lower log loss is better.

| Game | Predicted / eligible | Exact-score log loss | Uniform log loss |
| --- | ---: | ---: | ---: |
| CS2 | 124 / 669 | 1.379 | 1.412 |
| Dota 2 | 51 / 114 | 1.257 | 1.383 |

The November CS2 slice had 66 predictions from 501 matches (1.376 vs
1.411). The November Dota 2 slice contained one eligible match. The audit
had no fresh external comparison for either game.

### Use a local OddsPapi archive

For a backtest without connecting to the bot database, run:

```sh
go run ./cmd/backtest-odds-archive -since 2026-02-01 -bookmaker pinnacle \
  < fixtures.jsonl > training.jsonl
```

Use a separate input and output for each game. The default is CS2 for
legacy files without a game field. For Dota 2 pass `-game DOTA2` and set
`"game":"DOTA2"` on every record. A mismatched game stops the import
before output. Team IDs are scoped by game. Both final scores must be
explicit, including a zero. For BO2 use `FIXED_MAPS` with size 2.
The three prices must include 1:1. A two-way winner market cannot fill
in the missing draw. The offline reader uses the same market mapping as
the live adapter. Check actual provider coverage separately.

The command reserves stdout for training rows. Diagnostics on stderr identify
the one-based record number and validation step without echoing input or
rejected arguments. Discard the output file if the command fails.

Each record supplies `fixture_id`, two stable team IDs `first_team_id` and
`second_team_id` in the provider's orientation, `starts_at`, `available_at`,
`format` (`BEST_OF`, `FIRST_TO` or `FIXED_MAPS`), `size`, and the final
scores `first` and `second`. Supply the observed result-availability time in
RFC 3339, along with the actual match start. Include records before `-since`
so the rating can warm up. The optional `odds_history` field contains the
original [OddsPapi historical-odds response](https://oddspapi.io/en/docs/get-historical-odds).
The tool preserves the most recent state of each required outcome at T−15.
A suspended or missing outcome excludes the market. Conflicting prices
with the same timestamp and selection ID also invalidate that outcome. The oldest active
outcome supplies the freshness timestamp for the reconstructed board.

## Сравнение производительности перед релизом

Для воспроизводимого теста пересчёта турнира на PostgreSQL выполните

```sh
go test -tags integration ./internal/adapter/postgres -run '^$' \
  -bench '^BenchmarkTournamentSettlement$' -benchtime=3x -count=3
```

Каждая итерация обрабатывает один синтетический турнир. Для каждого опроса
внутри транзакции заменяются начисления и заново читаются места. Подготовка
данных, обращение к Telegram и время ожидания завершения матча исключены.
Все участники теста получают очки. Показатель `SQL/poll` включает начало
и завершение транзакции. Измеряйте обе версии в одинаковой среде.

| Опросы × игроки | SQL на опрос до и после | Время турнира до и после |
|---|---|---|
| 14 × 3 | 7 → 4 | 73,91 → 47,72 мс |
| 107 × 14 | 18 → 4 | 1 747,91 → 666,57 мс |
| 1 × 1 000 | 1 004 → 4 | 668,97 → 19,86 мс |

Таблица показывает медиану трёх серий по три итерации на локальном PostgreSQL 17
с трассировкой pgx. Исходная реализация из `c78733a` удаляла начисления
и записывала каждое отдельно. Теперь один запрос удаляет лишние строки
и обновляет остальные. Ошибка отклоняет весь набор. Время на сервере зависит
от нагрузки, числа голосовавших и доли верных прогнозов.

Снимайте базу и кандидат на одном заполненном снимке БД с одинаковым набором
запросов. Для Mini App зафиксируйте загрузку dashboard, смену игры и чата,
открытие истории и число запросов к API до появления первого экрана. Отдельно
проверьте пользователя с более чем 500 прогнозами, включая чат с редкими матчами.

```promql
histogram_quantile(0.95, sum by (le, route) (rate(http_request_duration_seconds_bucket{route=~"miniapp_.*"}[30m])))
rate(database_pool_acquire_wait_seconds_total[5m])
bot_database_state{state="outbox_oldest_due_age_seconds"}
```

Счётчик `database_pool_acquire_wait_seconds_total` включает всё время
успешного получения соединений. Чтобы выделить ожидание при пустом пуле,
сравнивайте долю таких получений и среднюю длительность ожидания в секундах.
Учитывайте, что ожидание может включать установление нового соединения.
При нулевом знаменателе данных для расчёта нет.

```promql
rate(database_pool_empty_acquires_total[5m]) / (rate(database_pool_acquires_total[5m]) > 0)
rate(database_pool_empty_acquire_wait_seconds_total[5m]) / (rate(database_pool_empty_acquires_total[5m]) > 0)
```

Сравните планы SQL для годового рейтинга крупного чата, истории отдельного
пользователя и выборки готовой пачки outbox. При установленном
`pg_stat_statements` сортируйте верхние запросы по `total_exec_time`, затем
проверяйте `mean_exec_time`, `calls`, буферы и типичные параметры. Запускайте
`EXPLAIN (ANALYZE, BUFFERS)` для обновлений outbox на изолированной копии внутри
транзакции с `ROLLBACK`. Сверьте число затронутых строк и время запроса при
пустой очереди, нормальной работе и накопившейся доставке.

Команда `/match_diagnostics <UUID матча>` в ЛС использует выбранный чат
управления. Она показывает дедлайн, состояние опроса и последнюю ошибку
доставки по матчу. Подробный текст ошибки доступен оператору. Команда
только читает состояние очереди.

Для браузерной проверки Mini App запустите
`node scripts/miniapp-browser-smoke.mjs` в среде с Playwright и Chromium.
Если Playwright установлен вне репозитория, задайте
`MINIAPP_PLAYWRIGHT_PATH` абсолютным путём к его `index.mjs`.
`MINIAPP_CHROMIUM` позволяет указать путь к готовому Chromium. Проверка
использует синтетические ответы API и проверяет фильтры, повтор после ошибки,
отказ в доступе, расписание, плей-офф и скачивание календаря.

### Result observations and historical cutoffs

Use the trailing `--observed-only` switch for strict receipt-time filtering
with `audit-internal-odds`, `audit-prematch-features` or `export-odds-training`.
For example, run
`cybersport-predictor audit-prematch-features 2026-12-01 2026-12-22 DOTA2 --at-poll --observed-only`.
An empty window indicates insufficient observations. Never fill missing receipt
times from scheduled or finished timestamps. Existing live model training
keeps its previous result eligibility. Only CS2 round scores can imply map
winners. Dota needs independent winner evidence.

Migration 165 starts a prospective journal in `match_result_observation`.
A result, changed score, format, pairing or withdrawal is stored in the
same transaction as the match. Null scores withdraw the previous revision.
The journal uses database observation time. No historical rows are seeded.
Revision one is the first journal entry, which can be a correction for a
pre-existing match. Repeated identical results do not advance the revision.
The strict query requires result_observed_at and delays the current version
until its latest observed revision. It conservatively omits corrected matches
before that revision instead of reconstructing superseded scores. Map details
require a separate observed timestamp before the cutoff.

Keep migration 165 during binary rollback. Earlier writers cannot maintain
this journal. Record the gap before resuming historical comparisons.

### Shared Gateway snapshots

In split mode each API replica still exports both sets of gauges. Gateways
sharing the database reuse one committed aggregate per UTC minute for
database state and per UTC quarter-hour for player activity. The first
request in a window computes it under a transaction advisory lock. A
waiting replica reads after the commit or takes over after a rollback.
Only the aggregate and its original sample time are stored. No user IDs,
chat IDs or individual predictions are copied to `gateway_snapshot`.
Use the original timestamp to assess freshness. Staggered replicas can
expose different windows until their next timer tick. Do not sum these
counts across replicas.

The compact role reads directly. Migration 185 is additive. On application
rollback leave the two versioned rows in place. Change the key version
before changing the payload contract or the interpretation of a gauge.
To exercise concurrent sampling and owner loss on disposable PostgreSQL,
run `go test -tags integration ./internal/adapter/postgres -run TestGatewaySnapshots`.

### Telegram operator view

Root operators can open `/provider_status` in a private chat. Gateway reads
the last successful competition sync recorded by Data, even when it is
stale. Use the same provider order, freshness thresholds and enabled
ranking sources on both roles. Gateway needs no sports API key. Compact
uses local observations first and consults the database before its first
success. Only compact can display the time of a local provider failure.
No failure body is included. Ranking sources share one database lookup.
A failed lookup is distinct from a source with no observations.
