# Preparing for multiple instances

Production still runs one bot. Keep its existing Compose command, endpoint and webhook.
No production failover or second writer is required for these checks.

## Process roles

Choose one role on the same image. Leave production unchanged.
Never combine an all-in-one process and split roles on the same database.

| Argument | HTTP | Jobs |
|---|---|---|
| omitted or `all` | All routes | Apply migrations and run every enabled job |
| `api` | Webhook, Mini App and operations | Local database and player activity samples |
| `delivery` | Operations only | Outbox, poll publication, closure, cancellation, recovery, menu cleanup, topic schedules, annual elections and crest emoji upload |
| `worker` | Operations only | Result acknowledgement, digests, holiday greetings and tournament previews |
| `game` | Operations only | Apply match snapshots, handle tournament reactions, queue closures, recover both vote queues, manage internal odds and reconcile settlements |
| `scheduler` | Operations only | Plan digests and confirmations, monitor health, register commands, configure the menu and announce releases |
| `data` | Operations only | Logo mirroring, rankings and startup cache refresh, PandaScore events, match snapshots and rosters, OddsPapi market previews and shadow collection for PropLine, MoviOdds and OddsLink |
| `intelligence` | Operations only | AI forecasts when OPENROUTER_API_KEY is set |
| `media` | Private renderer and operations | Static and animated card encoding, no timers or credentials |
| `maintenance` | Operations only | Retention and search key backfill |
| `migrate` | None | Apply migrations and exit |

When moving topic-schedules and annual-election to delivery, stop the old
scheduler before starting the new delivery process. Reverse the order on
rollback. Verify both jobs only on delivery. Keep DIGEST_CHECK_DELAY_MS
consistent for the election timer. The API still authorizes /schedule and
manual refreshes. Background edits must match the topic, message and
one-minute lease. A superseded worker cannot save its result or reactivate
a disabled schedule. Telegram can still accept an edit before cancellation.
Refresh never sends a replacement post. Preserve pending election claims
across upgrades and reconcile uncertain poll sends before any retry.

In split mode stop the previous scheduler before switching logo-mirror to
data and menu-cleanup and crest-emoji to delivery. Check their job metrics
before starting the new scheduler. Reverse the order on rollback. Keep the
same cluster lock names. The data pool budget includes a logo mirror session
even without a sports token. Media remains a private renderer without database
credentials. Set CREST_EMOJI_OWNER_ID consistently on API and
delivery when enabled. Empty or absent disables the feature.
API refreshes local emoji IDs from PostgreSQL every
WATCHDOG_INTERVAL (default five minutes). Each delivery process refreshes
after its upload pass even if a different replica held the lock. Compact mode
uses the same delivery pass. Only the lock holder uploads emoji.

Operations include liveness, readiness, metrics and version. Keep them private.
API verifies the bot identity and authenticates webhook requests. The single
scheduler needs database access and the Telegram token for commands, menu
setup and webhook inspection. Omit the webhook secret, media network,
crest configuration and provider credentials. Keep MINIAPP_URL, operator
destinations, alert thresholds, HTTP timeouts, DIGEST_CHECK_DELAY_MS and
WATCHDOG_INTERVAL consistent with compact. Scheduler skips identity lookup.
Stop the old scheduler first. Restore its webhook secret, media network,
crest configuration and original pool allowance before binary rollback. Maintenance reads only database credentials,
PORT, APP_LOG_LEVEL, APP_JOB_TIMEOUT, APP_SCHEDULING_ENABLED and retention
settings. Its pool defaults to four connections with a minimum of three
for two concurrent advisory locks and database work. Reserve these in the
aggregate pool budget. Its readiness checks writable PostgreSQL. It does
not initialize Telegram, sports providers, AI or public handlers.

When upgrading split deployments, start maintenance after migrations and
replace the old scheduler in the same window. Retention and search backfill
keep their existing advisory locks. During rollback, stop maintenance and
restore the previous scheduler. Compact deployments keep both jobs in all.
A single scheduler and a single maintenance process are sufficient.

For split upgrades, migrate first, replace the scheduler and start intelligence
with the same database, process and HTTP settings and its own OpenRouter key.
Omit the key from the other roles. An empty or missing key disables forecasts.
Intelligence uses four database connections by default, checks the writable
database and starts without Telegram or sports credentials. Stop intelligence
before restoring a scheduler that owns forecasts. Compact mode retains the job.

Migration 167 shares the free price check by provider, model and pricing policy
for up to one hour from the original lookup. Bump the policy when changing
validation. Dispatch keeps the cluster lock and checks remaining quota afresh
for each eligible batch. Price and quota failures block inference.

In split deployments, replace the scheduler before starting data. Move
ODDSPAPI_KEY, PROPLINE_KEY, MOVIODDS_KEY and ODDSLINK_KEY to data only.
Keep ODDSPAPI_BOOKMAKER consistent across processes. Empty or absent keys
disable their respective collectors. Each shadow source still requires
its existing quota checks. Data uses database, process and HTTP settings,
without Telegram or AI credentials. The default pool reserves two connections beyond the number of enabled jobs, with a floor of six. Explicit pools need at least three connections and at least one more than the enabled collectors
because each lock occupies a dedicated session. Keep one data replica until
multi-process quota and freshness comparisons pass.

In split mode pass PANDASCORE_TOKEN only to data. All roles share PostgreSQL.
Keep PandaScore settings consistent between compact and data.
Omitting the token on data disables events, match snapshots, deadline checks and roster sync. During a split upgrade,
apply migration 171, replace the scheduler and verify roster-sync on data.
For rollback stop data first and restore the old scheduler. The previous
image ignores the cursor, so allow one WATCHDOG_INTERVAL before restarting
the old roster timer.

For event discovery migrate through 173. Stop the old scheduler, start the
game process and verify event-reactions before enabling discover-events
on data. Keep SYNC_EVENTS_DELAY_MS and provider routing consistent. Only the scheduled discovery owner checks
provider freshness for readiness. All roles still check database writability. In compact mode all owns both timers.

Migration 180 records the latest successful competition gateway call per
provider in PostgreSQL. Readiness can reuse this evidence after a restart
or from another collector. Only configured providers inside the existing
freshness window count. Checks never trigger an external request. Stale
or missing evidence uses the original startup grace and failure thresholds.
A failed read cannot extend freshness. Attempts, quota responses and timer
ticks do not refresh it. Apply the migration before replacing collectors.
Failed writes retry on the next match sync tick with the original time.
Only the latest unexpired observation per provider is retained in memory.
The first upgraded collector needs a successful scheduled fetch to seed
the table. Older versions ignore it on rollback.

Discovery saves an event and its pending reaction together. A completion
supersedes a pending announcement. The consumer reads the current event
and uses existing per-chat offer and completion safeguards. Claims expire
after two minutes. Eight failed acknowledgements park a job. Monitor
`SELECT dead,count(*) FROM event_reaction GROUP BY dead` and investigate
sync failures before requeuing a reviewed row by setting dead=false,
attempts=0 and due_at=now() with a matching event_id, revision and dead=true.
Before rollback stop discovery, drain reactions and check for parked rows.
Keep migration 173 in place. Older schedulers ignore the queue.

The scheduled Outbox, match snapshot, event reaction and poll closure
consumers check for work in the statement that acquires the session lock.
An empty queue takes one query and leaves no lock held. The same lock keys
and owner checks apply when work exists. New arrivals after the statement
snapshot are visible on the next normal tick. Deferred Outbox entries,
expired recipient holds, pending cancellations and buffered votes linked
to an open or closed poll still wake the corresponding handler.
Reminders require an open unreminded poll with a Telegram poll ID.
AI also wakes for outstanding requests after closure so interrupted attempts
can be reconciled. Market previews and shadow sampling require an active
chat with market updates and an active event or target subscription.
The handler rechecks match scope, games, deadlines and provider budgets.
`TestScheduledLockIdleMinute` runs 96 queue ticks with an unlinked vote
plus one tick each for reminders, AI and market previews. On local PostgreSQL,
adding the three guards reduced statements from 111 to 99 and pool acquisitions
from 106 to 99. The sample excludes shadow sampling and measures database
calls only. It cannot predict production latency.

For match transfer migrate through 175. Stop the previous scheduler first.
Start game (apply-match-snapshots) and the new scheduler before data
(synchronize-matches). Keep SYNC_MATCHES_DELAY_MS and
SYNC_MATCHES_COLD_INTERVAL_MS consistent. Allow one more database session
on data for the fetch lock. Both jobs run in compact mode too.

The single match_snapshot row holds one versioned batch across all chats.
Admission precedes provider access. While a batch is pending, the producer
skips fetching. A revision check rejects old publishers and old acknowledgements.
The consumer polls every two seconds. For a ready batch it tries the match
write lock before claiming the payload. Busy ticks increment the
match_snapshot_lock / lock_busy metric without spending an attempt or
allowing a fresh provider request. The consumer holds the lock through
application and clears the payload with the completeness flags in one
transaction. Migration 181 persists the earliest retry time across restarts.
The first claim is immediate. Further claims wait at least 5 seconds after
the first claim and 15 seconds after subsequent claims. Successful completion
clears the delay. After 16 seconds of processing, the consumer saves a
checkpoint after a successful match if more remain. It never advances past
a failure. Each checkpoint retains the complete version 1 batch, its original
observation time, pending offers and tournament completion IDs. An older
binary can replay the whole batch. A restart checks the last processed ID
in result priority order before skipping the completed prefix. A checkpoint
resets the attempt count to one for the current run. Three interruptions
without further progress trigger a refresh on the next claim. If the payload is corrupt, use the local subscription and outstanding
result catalog to request refresh. Newer versions require a compatible reader.
Check age and interruptions without exposing the payload.

```sql
SELECT now()-queued_at AS age, attempts, retry_at, abandoned, abandoned_at
FROM match_snapshot;
```

On rollback stop data first. Wait for queued_at to become null before
stopping the consumer and restoring the previous release. Never replay a
stale batch after running an older writer. Keep migrations 174 and 175 installed.
Regular and full sweep times, pending retries and interrupted full sweeps
follow the producer revision in PostgreSQL. Retain one collector until
provider usage and freshness have been measured under failover.

Game runs without Telegram, provider or AI credentials. Migration 191
adds a single bot identity for the split deployment. Gateway records the
numeric ID returned by getMe before serving requests. Concurrent gateways
must agree. A different ID stops startup. A token rotation for the same
bot needs no database change. Use a separate database for another bot.

Game scans pending native votes in pages of 64 polls. It locks and reads
each eligible poll in one statement with SKIP LOCKED. A busy poll keeps
its receipts until another sweep, while the cursor advances to later pages.
Interactive votes still use the blocking path with the webhook time limit.
Closure and settlement keep their existing locks and deadline checks.

Game owns recover-odds-votes. Before the first binding it leaves receipts
untouched. Once bound it can drain the inbox even while every Gateway
is offline. Each Game replica claims up to
32 due receipts with SKIP LOCKED. Within the first 128 due receipts per
bot, each poll gets one turn before another receives a second turn.
After a two-second timeout the worker skips further receipts for that poll
in the current pass. They remain durable and become eligible after lease
expiry. Other polls can use the remaining ten-second batch budget. A backlog
beyond the lookahead or several blocked polls can still delay recovery.
The worker releases the connection before
applying votes. A retry requires the same unexpired 30-second lease.
The immediate webhook path can still consume its own receipt.
Both vote writers take FOR NO KEY UPDATE on the poll. This allows the
foreign key check for a new odds receipt while keeping vote changes,
closure and settlement mutually exclusive. Receipt time still determines
eligibility. A queued receipt alone does not grant points. Deletion
and the vote commit together, so only one transaction can win.

The isolated roles lab submits the same separate contest callback twice
through Gateway with a database constraint blocking the immediate write.
It checks the original receipt before restarting Game with Gateway and
Delivery stopped. Recovery must preserve the option and first receipt time,
consume the inbox entry and leave no duplicate revision or native vote.
Only the disposable lab installs the fault constraint.

For a split upgrade apply migration 191, start the new Game and roll one
Gateway. Check that game_bot_identity contains one row and verify the
Game timer before retiring the last old Gateway. For a single Gateway,
allow one recovery interval after replacement. On rollback restore the
previous API timer before reverting Game. Leave the additive table in
place. Compact continues to use its verified ID inline before advancing
odds and does not depend on the split binding. Match the compact settings
for rankings, polls, timeouts, operator notifications and Mini App links.
Reserve at least 12 database connections for game (the default). Add this
pool to the total before split deployment. Verify all eleven game jobs with reminders enabled and
absence of public routes. Stop game before restoring an older scheduler
that owns these timers. Publication repair runs in delivery.
Vote intake still runs in API.

Move poll-reminders to game before retiring the previous scheduler.
Keep POLL_REMINDER_LEAD identical on game and delivery, and carry over
POLL_REMINDER_CHECK_DELAY and POLL_REMINDER_PARTICIPANT_WINDOW to game.
Zero lead disables the timer. Old and new owners share the advisory lock
and transactional claim. Delivery rechecks the vote and deadline.
On rollback restore scheduler ownership before reverting game.

For split delivery apply migrations 177 and 178 first. Stop the old scheduler and
worker before starting delivery. Verify outbox, close-due-polls and repair-poll-publications
on delivery only. Start the new worker and verify confirm-results there.

Start worker with event-eve and holiday-greetings before retiring the old
scheduler. On rollback restore scheduler first. The same advisory locks and
transactional claims protect overlapping versions. Keep EVENT_EVE_LEAD
consistent across worker, game, delivery and API. Empty uses 24h,
negative disables previews. Worker serializes the three report jobs within
its existing pool so confirmation can proceed independently. Compact keeps
its separate timers. Only active chats with matching opt-ins enter each scan.

Upgrade worker before scheduler. Verify prepare-digests on worker and digests
on scheduler. Both use DIGEST_CHECK_DELAY_MS. Scheduler records due periods
in scheduled_report. Worker claims each revision together with its outbox
write. Delivery checks preferences and revision again before sending.
Compact runs both phases under the original digests timer. Roll back scheduler
first. Its combined timer shares the preparation lock with the new worker.
Keep scheduled_report intact throughout.
Replace producers only after the new consumer is ready. API and game
enqueue a versioned telegram.match-poll request per match and chat under
the publication lock. Delivery reloads the match, current audience, topic
and announcement window. It uses the same poll lock, attempt tracking
and receipt recovery as direct compact publication. An ambiguous send
stays reserved. Telegram poll posts never follow redirects. An HTTP 3xx
or 5xx keeps the claim even if the body suggests retrying without media.
Do not clear the attempt to retry. Interactive responses remain in API.

Upgrade Game first and verify recover-poll-votes before upgrading Delivery.
Reverse that sequence on rollback. Game replays buffered votes for bound
open and closed polls independently of Delivery at SYNC_POLL_CLOSE_DELAY_MS.
Compact runs the same two independent timers. Each closing poll still
drains its own inbox under its row lock before stopPoll.

Stop the old game timer before transferring close-due-polls to delivery.
Game queues closures with the match snapshot. Delivery also discovers
expired deadlines. It locks the match and poll, checks the claim revision,
and re-evaluates the current status and deadline before stopPoll. A failed
transaction leaves the request due after 5 to 160 seconds of backoff.
Only stopPoll can be retried after uncertain closure. A successful commit
records the poll status, removes the request and wakes pending settlement.
Open polls block their own result and that chat’s tournament recap.
Monitor pending_poll_closure counts, attempts and overdue retry_at.
Drain the queue before restoring an older game and delivery pair.
Keep migration 178 in place. Compact still closes directly.

Delivery uses the Telegram token, no webhook or sports keys. Worker only
needs process and database settings. Default pool limits are 10 for API,
8 for scheduler, 22 for delivery and 4 for worker. Including game,
maintenance and intelligence this totals 64 plus the data pool. Budget
extra connections for operations and migrations. Explicit per-role
DATABASE_POOL_SIZE overrides defaults.

Before rollback stop split producers, drain pending telegram.match-poll
requests and resolve any held or exhausted rows. Check only counts.
Older workers cannot consume these requests. Stop delivery before restoring
the previous worker and scheduler with their previous credentials. Retain
the additive index. Never start compact alongside the split processes.

For deadline checks migrate through 176 before starting the new roles.
Upgrade outside active poll windows. Stop the old scheduler and start game
before data. Verify check-poll-deadlines on data and apply-poll-deadlines
on game. Add one session to the data pool budget. The provider check uses
the existing 20-second window and at most one external retry. The response
is shared by match across chats. A queued answer suppresses another fetch.
Game checks every second and compact also triggers consumption on receipt.
Claims expire after two seconds, with three local attempts before expiry.
The consumer checks the response lease before applying a change and again
at acknowledgement using the database clock. Schedule updates, poll deadlines
and acknowledgement share a transaction. Losing the lease rolls back the
change and leaves the response available for local recovery. Compact sends
Telegram reactions only after commit.
Responses expire at the original deadline. A newer revision or changed
match version invalidates the response. Poll closure never waits for Data.
Check counts without reading payloads.

```sql
SELECT count(*) AS pending, count(*) FILTER (WHERE attempts>=3) AS exhausted
FROM deadline_response;
```

For rollback stop Data and drain pending responses before restoring the
older roles with their required PandaScore credentials. Leave migration
176 installed. Recheck job ownership and open polls before resuming.

For split rankings, migrate through 172 and stop the old scheduler before
starting the new data role. Keep VALVE_VRS_ENABLED, VALVE_VRS_SYNC_INTERVAL,
OPENDOTA_ENABLED and HLTV_ENABLED consistent across readers and data. Move
APIFY_TOKEN, APIFY_MAX_TEAMS and APIFY_RANKING_CHECK_INTERVAL to data only.
Preserve DEPLOY_NOTIFY_CHAT_IDS on data for administrative alerts via Outbox.
Do not enable additional providers during migration. For rollback stop data
before restoring scheduler credentials and the previous scheduler.

Ranking jobs check admission in PostgreSQL at most five minutes apart.
Each job has its own next run time and revision. If a process disappears,
the reservation expires after five minutes. A superseded worker cannot
move the next run time. The existing per-source locks and Apify period checks
still apply. Startup cache reads have separate five-minute reservations.
This coordinates scheduling only. It does not fence every ranking write
or prove that additional replicas are safe for provider quotas.

The roster sweep reserves one batch per game in roster_refresh before
network I/O. It takes up to 60 distinct teams in UUID order, resuming after
the previous batch and wrapping once. Only playable matches in followed
events qualify. Empty batches do not advance the cursor. The next sweep
uses the existing watchdog interval even after a crash. Claims are separate
from HTTP quota reservations. Every page still uses the shared PandaScore
regular budget, preserving the deadline reserve.

Split poll publishers use the existing PostgreSQL market cache without
needing registry or provider credentials for odds. Stop data before restoring
a scheduler that owns these timers and return the keys to that scheduler.
The compact all process retains the same four optional jobs. Event discovery and
match fetching run in data. Game consumes both queues.

Each database-backed runtime role checks all required migration versions before starting
without applying changes. A newer additive migration is allowed. Check
compatibility separately. Budget connections across all pools. Use one
scheduler until startup effects and writes are fenced. Keep webhook registration
in the existing deployment job and route traffic only to ready API processes.

For a disposable local exercise, set `ROLE_TEST_IMAGE` to the candidate image
and run `ansible-playbook -i localhost, ansible/roles_lab.yml` at the repository
root. The playbook creates a unique Compose project with an internal network,
fixture credentials, a mock server and PostgreSQL. It waits for the migration
and ten ready processes across nine roles, checks receipt expiry and timer
ownership and removes the project. Both API replicas must acknowledge the
same synthetic early vote. PostgreSQL must retain one receipt and one
buffered vote with identical timestamps, unchanged after scaling down to
one API and replaying the update.

Before starting any application container, the lab invokes the Ansible
`pool_budget` role on the disposable writable PostgreSQL 17 database.
Provide `pool_psql_argv` as a list ending in a quiet, tuples-only psql
command with ON_ERROR_STOP enabled. Use a protected credentials file.
Set `pool_sizes` to effective per-role connection limits and `pool_instances`
to one entry per process at peak, including overlapping replacements.
Count media as zero. Reserve `pool_headroom` for operations, migrations
and other clients in addition to PostgreSQL reserved slots. The check
does not allocate slots or discover unrelated clients. Recheck before
scaling and compare each running pool metric against the plan.

The fixture permits 94 connections after PostgreSQL reservations and
three operational slots. One copy of each role requires 77. A second API
brings this to 87 and a third is rejected before startup. These figures apply
only to the fixture settings. Production remains compact.
The release smoke also checks HTTP isolation with scheduling disabled.
These tests do not exercise provider availability or multi-host failover.

### Outbound Telegram pacing

Split roles reserve capacity before every Bot API attempt, including identity
lookup, retries and media uploads. Migration 162 stores a single global clock
and one rolling minute of send times per numeric destination. Keep one bot
per database. Reservations commit before network I/O. Waiters release the
database connection and retry admission after the reported delay. Failure
to reserve stops the call. A 429 extends the destination cooldown, or the
global cooldown for calls without a destination. Failed cooldown writes
emit a warning. Idle destinations expire after 30 minutes or after a longer
cooldown, with bounded cleanup on subsequent admissions.

The all-in-one process keeps cooldowns across jobs in memory, including
pauses longer than the idle cache lifetime. A restart loses this local state.
A failure before transport or cancellation during a retry wait after a
definite refusal releases the poll reservation. Once transport starts, a
disconnect or ambiguous timeout still requires reconciliation. Both paths charge
interactive retries and return long rate limits without retrying early.
Drain before switching modes. Measure contention and callback latency on a
representative workload before enabling multiple replicas. The HTTP webhook
flood guard remains local to each process. Provider caches still need
separate coordination.

In split mode Gateway uses one PostgreSQL token bucket per bot and actor
for commands and callbacks after update deduplication. The default burst
is four actions with two tokens replenished per second. A rejected action
does not extend the wait. Only numeric keys and the next full time are
stored. Admissions prune up to eight buckets idle for ten minutes after
refill. Maintenance sweeps the remainder. Compact keeps its local bucket.
Payment updates and native poll answers bypass this guard. A limited odds
vote or an unavailable admission store returns an error for redelivery.
A limited ordinary callback receives the existing empty acknowledgement.
Migration 186 is additive. Retain the table on rollback.

## Isolated card rendering

Use the same image digest for media and its clients. The optional
`--media` argument on api and delivery enables a private HTTP
client for matchcard scenes. Compact keeps local rendering. Start media
first and verify its readiness after the startup PNG check. Media has no
database, Telegram or provider configuration. In the roles lab only the
two callers and media share the internal render network. Never publish
port 8080 of media, forward requests through the public gateway or attach
untrusted services to this network. With MEDIA_TLS_DIR absent or empty the protocol carries
display names and images in plaintext. Keep that mode on one trusted host.

For encrypted transport add `-f docker/compose.media-tls.yml` after the
roles file. Only that overlay requires MEDIA_PKI, an absolute directory
outside the checkout with api, delivery, media and probe subdirectories.
Mount each credential set read-only. Each contains ca.pem (dedicated trust
bundle), cert.pem (leaf followed by intermediates) and key.pem readable
only by the service account. Never mount the signing key. Use a single
DNS SAN equal to the directory name, serverAuth for media and clientAuth
for the others. Resolve media privately. Allow only the callers to reach
port 8080. The probe can read readiness and metrics. API and Delivery
can call the render path. TLS 1.3 is required. Invalid local credentials
stop startup and failed connections never retry over HTTP.

Credentials load at startup. Rotate by distributing overlapping trust
bundles first, restarting peers, replacing leaves and restarting again.
Verify readiness, metrics and a rendered card from each client before
retiring old trust. Roll back with the previous matching image set and
still-valid credentials. Never remove the overlay across hosts.
For disposable CI credentials run `bash scripts/media-tls-lab.sh` with
ROLE_TEST_IMAGE set. Do not reuse the lab keys or fixture configuration.

The client sends a scene, original logo bytes and its build revision.
A different revision fails closed. Requests are capped at 12 MiB, scene
JSON at 128 KiB and output at 8 MiB. Media admits two renders at once.
Inspect `media_render_requests_total` by HTTP code, especially 503 for
saturation. The image cache retains up to 16 outputs and 24 MiB for
five minutes of reuse. Public animation caching in PostgreSQL and
Telegram file reuse stay on the caller. The local encoder gate is acquired
before entering the PostgreSQL cache transaction. Deadlines still apply.
If media fails, still images can render locally. Mini App retries a failed
animation as a still within its request deadline. Telegram delivery retains
its existing per-surface fallback rules. To roll back, remove `--media`
and restart the callers before stopping media. No schema change is needed.

The release smoke requests a PNG and GIF through the Mini App endpoint,
checks the media counter for cache reuse, then stops media and requests
a different language to force the still fallback. This does not measure
multi-host capacity or qualify the split profile for production.

## Startup load

Compact and split processes share the first-run offsets in
`cmd/bot/startup.go`. Scheduled deadlines, closures, vote recovery, match
sync, AI and outbox work start immediately. Non-urgent jobs wait at most
half their configured interval, up to 41 seconds for activity. Explicit
delays take precedence. Periodic runs still wait a full interval after
completion. Job registration precedes the first run.

The two one-time ranking cache reads start after 52 and 82 seconds.
Their timeouts start after the wait. Shutdown cancels pending starts.
Interrupted updates stop matching teams and leave the last successful
ranking timestamp unchanged. The next refresh may repeat completed rows.

During rollout compare connection acquisition time, canceled acquisitions,
readiness and deadline completion with the previous image under equal load.
Check actual vote revisions and closure status before accepting a pilot.
Offsets do not guarantee isolation across simultaneous replicas.

## Migration job

Run the candidate image with the single argument `migrate`. Inject only
`DATABASE_URL`, `DATABASE_USER` and `DATABASE_PASSWORD` through the deployment
secret store. Use a direct PostgreSQL connection or session-affine TCP proxy.
Do not pass pool options in the URL or use transaction pooling. No provider
credentials, Telegram token, HTTP listener or scheduled tasks are needed.
Normal single-node startup still applies migrations.

The migrator rejects a standby or read-only session. It opens a private
single-connection pool and takes a PostgreSQL session advisory lock named
`cs2predictor:schema` before inspecting the goose version table, including on an
empty database. The wait is bounded to five minutes. Database timeouts can
stop it earlier. Closing the session releases the lock. Each replacement
connection must acquire the lock again. Up and operator-controlled down
operations share the lock. Up checks for pending migrations before returning.
The lock serializes cooperating clients on one primary. It cannot fence a
former primary or protect against an older binary without this protocol.

1. Back up the database, verify restoration on an isolated database and retain
   the current image for rollback. Serialize deployments including old binaries.
2. Apply only additive changes compatible with the previous image. Run one
   migration job per database and stop the rollout on any error or timeout.
   Inspect applied versions and primary identity before retrying.
3. Start the candidate. Verify readiness, a signed read, a duplicate update
   and award history. Stop on missing versions, mixed writes, duplicate
   actions or a readiness failure. Return to the previous compatible image
   without automatically downgrading the schema.
4. Backfill in bounded batches. Remove old columns only after all older readers
   and writers have drained and the rollback window has ended.

The release smoke test uses an isolated PostgreSQL 17 database, an existing
award, a standalone migration without a bot token, normal candidate startup,
webhook replay and application rollback. The integration suite also starts
three migrators against an empty database and checks a canceled lock wait.

## State and remaining gates

| Component | Current ownership | Required before active-active |
|---|---|---|
| Telegram updates | Native vote inbox and leased handling of other updates | Extend durable processing to callbacks and other actions, fence changes by owner |
| Outbound delivery | Outbox, recipient holds and delivery receipts in PostgreSQL | Protect ambiguous sends and ordering across workers after lost ownership |
| Jobs | Startup and timers in cmd/bot, ClusterLock on a dedicated session | Fence startup effects and reject stale revisions on write |
| Limits and caches | Database reservations and cooldowns, process-local Telegram limiters, OpenRouter catalogue check and PandaScore maps cache | Shared limiting and request coalescing, prove equal usage at the same load |
| Readiness | Writable session checks, HTTP health endpoints and local job metrics | Role checks, reconnect and drain tests, bounded aggregate pool use |
| Files | Embedded Mini App, host backup timer and local deployment metadata | One backup owner, independent WAL archiving, verified PITR and a shared release revision |

Target three independent VPS nodes with one stable webhook behind a redundant
load balancer. Each node uses local HAProxy to reach the sole writable
PostgreSQL 17 primary. Patroni coordinates two replicas through a three-member
etcd cluster. Require at least one synchronous acknowledgement and verified
fencing before promotion. Preserve independent S3 backups and WAL.

Before cutover, exercise session loss, worker death, duplicate votes, deadlines,
unknown Telegram outcomes and primary replacement on an isolated stack.
Measure recovery time and data loss. For failback, fence the former writer,
verify timeline and replay position, rebuild it as a replica if needed,
restore synchronous redundancy and perform a controlled switchover only
after reconciliation. Quorum loss, fencing, independent PITR and full-node
loss require separate infrastructure acceptance.

### Loss of a job session

ClusterLock checks writability when acquiring a lock. For jobs running longer
than five seconds it also probes that dedicated session every five seconds
with a three-second timeout. A failed probe cancels the action context and
discards the connection. Unlock failures reach the caller even when the
action returned success. Treat the outcome as uncertain before retrying
external operations.

Cancellation is cooperative. A new owner can start before the previous
action observes cancellation. Critical writes still need a transactional
ownership revision check. The isolated session termination test covers
cancellation, takeover and pool recovery on one primary only.

The outbox dispatcher binds completion, failure, deferral, discard and
recipient holds to the backend holding its advisory lock. These writes
serialize with the heartbeat. They cannot borrow a new connection after
session loss, even when detached from cancellation for shutdown. Each
acquisition has a distinct handle retired before unlock. This protects
those database writes on one primary. It cannot revoke an HTTP request
already sent, prevent split brain or fence unrelated jobs. Reconcile
receipts and ambiguous attempts before replay.

### Database readiness

Runtime connections check recovery and transaction read-only state on
connect. Readiness repeats the check on a pooled connection and discards
a failed session. The database probe has three seconds including pool
acquisition. Optional enrichment reads share a five-second request budget.
Liveness does not query the database. Read-only research and archive dry
runs remain usable on a replica.

A runtime pool admits normal connections concurrently. After a dial,
authentication or writable-session check failure, new connections use
one probe at a time per pool with a 100 ms delay doubling to one second.
Waiting for admission is capped at five seconds. This does not extend
the caller deadline. A successful writable probe restores concurrency.
A failed attempt from an earlier generation cannot reset the gate.
Existing sessions remain independent of admission.

CI runs `scripts/release-image-smoke.py --promote-replica --cpu-pressure` on a disposable
internal Docker network. It takes a physical backup, starts PostgreSQL 17
streaming replication, verifies the vote on the standby, removes the old
writer and moves the database alias. Readiness must fail while liveness
succeeds. The test promotes the standby, verifies recovery without a bot
restart and checks duplicate delivery, revoting and application rollback.
It waits for replay before the cutover. It does not measure RPO or RTO,
exercise quorum or verify infrastructure fencing.

The CPU check limits only the disposable candidate to 10 ms per 100 ms.
It checks cgroup v2 `cpu.max` and an increase in throttled periods, then
verifies the quota is removed before repeating the same traffic. Each run
pairs two authenticated results reads and a readiness probe in 64 rounds,
adding a webhook every fourth round to respect the default burst limit. The first vote arrives under pressure. All subsequent deliveries
replay it. The database must contain one revision and the bot must stay up.
The output reports p95 and maximum latency by endpoint. The two samples
include different cache warmup and first-write costs. Use these results
for regression checks only. Host CPU steal and database contention still
require separate production measurements.

One sampled session cannot prove that every pooled session is current.
The proxy must close old sessions on demotion and fencing must prevent
split brain. A read-only session test does not simulate a primary election.

### Match poll delivery

Before sending a match poll, the gateway commits a short reservation on a
separate connection. Keep spare pool capacity for this write while the
publication transaction holds its draft lock. A refusal releases the
reservation by token. On success, removal commits with the poll IDs, option
bindings and odds. A process crash, malformed receipt, network failure or
lost commit can leave a reservation. The scheduler skips these drafts.

Delivery retires an uncertain outbox request as `poll_unconfirmed`
without marking it published. The separate reservation and any receipt
remain intact for reconciliation. Explicit Telegram refusals can still
retry. The roles lab drops a mock response, replaces delivery and requeues
the same request alongside another destination. The mock must see only
one send per destination and the original reservation must survive.

Monitor `bot_business_operations_total{operation="poll_ensure",result="unconfirmed"}`
and check the database for interrupted attempts, including process crashes
that could not record a metric.

```sql
SELECT count(*) AS unresolved, count(a.acknowledged_at) AS acknowledged
FROM match_poll_attempt a JOIN match_poll p ON p.id=a.poll_id
WHERE p.status='OPEN' AND a.attempted_at < now() - interval '2 minutes';
```

Migration 163 records only the returned poll ID, message ID and database
timestamp on the independent reservation before binding. An acknowledged
hold survives rollback and cannot be released as a refusal. A missing
receipt remains ambiguous, including attempts predating migration 163.
These IDs alone cannot reconstruct the published odds or options.
Keep migration 163 during binary rollback to preserve evidence.

Migration 164 adds a temporary publication snapshot to the same receipt
when all option labels map to unique Telegram persistent IDs. It includes
the chat, topic, fixture, ordered teams, deadline, scoring mode, options
and original odds, excluding voter data, media and raw responses.
The minute publication sweep checks the draft and current fixture before
kickoff. Each recovery transaction skips a locked draft or receipt and
leaves it for the next sweep. This keeps unrelated polls moving during
concurrent delivery. Under the draft lock it restores the acknowledged timestamp,
binds the options and original prices, queues the usual publication work,
attempts early answer replay and clears the reservation in one transaction.
Replay uses a savepoint. If a vote write fails the binding can still commit,
and the close sweep retries the queued answers. Retention protects pending
answers for a complete receipt while the draft is open before its deadline.
Recovery never invokes sendPoll or fetches odds. Missing snapshots,
inconsistent fixtures, inactive chats and expired deadlines remain for
review. Check these before reverting to a worker without recovery.

The roles lab forces a binding rollback after the mock accepts a BO3 poll.
It stops delivery, accepts an early vote by persistent option ID, changes
the default scoring mode and starts a replacement. Recovery must preserve
the original publication time, points mode, options and vote time. A replay,
a changed vote and a delayed older update must leave two revisions and
the latest choice without another poll.

Pause publishers before reviewing unresolved deliveries. Verify the actual
Telegram message, deadline, teams, options and frozen line. Do not retry
on elapsed time alone. If delivery cannot be determined, keep the hold.
Before rolling back to a binary without this guard, drain publishers and
require zero unresolved open attempts of any age. Keep migration 158 in
place. Cleanup removes old holds only after the draft closes or disappears.
Annual ballots use a separate send token per chat, year and round. The
scheduler excludes held ballots. Receipt persistence clears the token and
queues the closure check atomically before pinning or posting a widget.
Before reverting to a version without this protection, stop election jobs
and require zero rows from the following check.

```sql
SELECT true AS held FROM annual_election
WHERE send_attempt IS NOT NULL LIMIT 1;
```

### Native vote inbox

A standalone Telegram poll answer uses the authenticated bot ID and update
ID as a receipt key. PostgreSQL commits the receipt and replay data in one
statement. A failed insert returns HTTP 500 for redelivery. A committed
answer can return 204 even when applying the vote fails. The webhook gives
immediate processing up to two seconds after storage. Keep the close sweep
running to recover pending votes after a crash.

The existing early-vote queue holds only the fields needed to replay an
answer. A poll lock serializes replay. Removal, vote changes, revision
history and any recount request commit together. The original receipt time
controls eligibility. The per-voter watermark rejects stale updates. The
queue also covers a vote received before the poll ID was bound. Other
chat actions still use update leases.

Processed receipt keys follow the processed-update TTL. The sweep protects
queued data for bound open and closed polls. Investigate overdue buffered
votes before rollback. Drain webhook traffic and pending votes first,
including votes on closed polls that older sweepers would skip. Avoid
mixing old and new webhook handlers during the switch. Keep migration 160
on binary rollback. Receipt keys are bot-scoped, but the poll catalogue
and replay queue still assume one bot per database.

### Separate odds contest callbacks

The webhook records the first receipt before checking membership and button
scope. Before authorization, a transient failure still requires Telegram
redelivery. After authorization, one statement checks the current lease,
completes that update and stores the choice for the authenticated bot.
The inbox keeps no callback token or original message. A failure to show
the confirmation cannot reopen a committed choice.

Immediate application has a two-second budget. The scheduled odds lifecycle
recovers interrupted work in bounded batches. Removing the queued data
and recording the choice share a transaction. The database rechecks the
destination, active chat, series, participants, snapshot, scheduled deadline
and actual kickoff. An authorized receipt can survive closure of a managed
poll. Direct Mini App writes still require an open contest. The existing
overdue vote gauge includes both queues after five minutes.

Drain callbacks and verify the inbox is empty before reverting to an older
worker. Keep migration 161 in place on binary rollback.

```sql
SELECT count(*) AS pending FROM telegram_odds_vote_inbox;
```

### Answers without a linked poll

`PredictorUnlinkedVotePolls` counts distinct Telegram polls with buffered
answers older than five minutes and no matching game, election or settings
survey. A fresh positive observation sustained for two minutes triggers a
warning. Inspect before the 24-hour retention cutoff. Keep identifiers and
answer contents out of logs. Verify the original Telegram message, poll ID,
teams, deadlines and delivery history. Never infer identity from neighboring
message numbers or option indices. Do not copy answers into another poll,
backdate votes or resend an uncertain publication.

### Vote inbox load check

Run on an isolated PostgreSQL 17 testcontainer with Docker available.

```sh
go test -tags integration ./internal/adapter/postgres -run '^$' -bench '^BenchmarkVoteInbox$' -benchtime=1x -count=4
go test -race -tags integration ./internal/adapter/postgres -run 'TestConcurrentVoteInbox|TestEarlyTelegramVotes' -count=3
```

Each sample sends 96 votes, 96 changes and 96 duplicate deliveries to one
BO3 poll with an eight-connection pool. The check requires 192 receipts,
an empty queue and all 96 final choices at option 1. Timings cover
ReceiveTelegramVote through the immediate replay attempt, including duplicate
deliveries. SQL counts include transaction control statements observed by pgx.
Pool wait is cumulative empty-pool wait divided by 288 deliveries.

Local arm64 medians of four runs on 954c294 and the single locked read
implementation, in milliseconds except the last column.

| Workers | Read path | p50 | p95 | p99 | Pool wait/update | Queries/update |
|---|---|---:|---:|---:|---:|---:|
| 1 | Original | 3.46 | 4.26 | 5.28 | 0 | 11.67 |
| 1 | Locked | 2.90 | 3.48 | 4.09 | 0 | 9.67 |
| 16 | Original | 36.42 | 57.29 | 80.30 | 14.03 | 10.22 |
| 16 | Locked | 18.23 | 45.26 | 73.23 | 8.36 | 7.30 |

The test uses synthetic data and one database host. Repeat on the target
hardware with production-sized history before using these figures for sizing.

### Concurrent replay across matches

Two matches can have the same voters in reverse arrival order. The poll
locks are independent, but the profile upserts contend on telegram_user.
Replay therefore orders by user ID, then receipt time and update ID within
each user. Profile and vote writes use one SQL statement.

```sh
go test -race -tags integration ./internal/adapter/postgres -run '^TestOppositeVoteBatches$' -count=10
```

With 48 players voting and changing their choice in both polls, plus one
extra change per match, the original replay left 97 updates queued in
three of three runs. PostgreSQL reported a deadlock in a separate reproduction.
Ten local runs after ordering preserved 194 revisions, 96 final choices
and an empty queue without a second sweep.

A separate comparison of BenchmarkVoteInbox alternated builds based on
aca52a5, eight samples each. Median p95 in milliseconds fell from 3.84
to 3.65 serially and 50.69 to 46.50 with 16 workers. Median SQL counts
per update fell from 9.67 to 9.00 and 7.30 to 6.64 respectively. These
are single-poll lab measurements. They do not measure production latency.

### Recurring scans across processes

Migration 166 adds one durable row per recurring scan. The first consumer
is result confirmation. Scheduler queues the current database minute and
worker checks for work every ten seconds. Compact mode runs both. Multiple
ticks coalesce while a scan is unfinished because the outbox retains the
individual events. Do not use this queue for votes, event fan-out or
non-transactional sends.

The worker claims a matching schema version and increments a persistent
revision. A claim expires after 45 seconds. The transaction has a 40-second
limit and must still own the unexpired revision when it commits the result
acknowledgements, unpin requests and completion. A failed operation releases
its lease with a delay of ten seconds per attempt. A dead worker leaves its
lease for takeover. After three attempts the next claim marks the run failed.
The last failure timestamp and cumulative count survive the next scan.
No Telegram payload or raw error is stored here.

The isolated roles lab stops the scheduler and delivery, seeds a result
with its delivery receipt and pauses the worker transaction after it
writes the acknowledgement and unpin. It kills the disposable worker and
starts two replacements. The test checks rollback, original lease expiry,
one new claim, one committed acknowledgement, one queued unpin and unchanged
award rows. The barrier and audit triggers exist only in the disposable
database. No real Telegram delivery or production failover is exercised.

Check `recurring_jobs_stale` for jobs older than five minutes and
`recurring_jobs_failed_15m` for exhausted runs. Both require a healthy
sampler. Verify initial registration separately after rollout. Stop old
workers before replacing the split pair. For binary rollback leave the
additive table in place. The previous worker directly scans the same outbox.
The existing receipt requirement and row locks still protect delivery.

### Compact startup verification

With custom crests enabled, production deployment checks the bot container
after Compose readiness and before recording the release. The same container
must stay healthy with zero restarts and complete the delayed crest-emoji
callback within five minutes. Failure enters the existing rollback path.
The callback metric verifies process survival. Check upload errors separately
before claiming new Telegram emoji were created. For emergency rollback to
v1.126.0 disable CREST_EMOJI_OWNER_ID until a fixed image is running.

### Telegram command and menu setup

Apply migration 184 before starting the scheduler or compact bot. Startup
serializes menu setup on a dedicated PostgreSQL session. Each confirmed
operation records the bot ID, scope/language slot, payload digest and expiry.
No command body, token or Mini App URL is stored. The next startup skips
unchanged receipts younger than 24 hours. Changing MINIAPP_URL updates just
the menu button. This is a startup check, not a daily polling job.

A partial failure retries up to twice after one and two minutes, respecting
a longer Telegram cooldown across restarts. A lost acknowledgement can cause
an idempotent setting to be applied again. The lock does not fence Telegram.
On rollback keep migration 184. If an older binary or an operator changed
settings outside this mechanism, expire only the affected bot's non-cooldown
rows before restarting the current scheduler. Preserve any active cooldown.

### Grouped processes on the isolated standard stack

Run `ROLE_TEST_IMAGE=<local-image> bash scripts/media-tls-lab.sh`.
Use the lab override only with the disposable database and mock endpoints.
The standard layout keeps API, Worker, Maintenance, Delivery and Media
separate. Media retains its own resource limit and has no database pool.

| Command | Credentials | Lab pool cap |
| --- | --- | ---: |
| game-scheduler | Telegram client token, no webhook secret | 20 |
| data-intelligence | Data credentials and optional OpenRouter key | 14 |

With one API the configured caps total 74 connections, down from 77.
These are admission limits. Measure actual contention, memory, deadlines
and provider usage under equal load before a production rollout.

Check writable capacity with the complete replica list first. Stop the
four independent owners before starting either group. Keep the same
database and queues. Compare each process's registered timers with the
union of its predecessors and verify the pool gauges. On mismatch, stop
both groups before restoring the four original roles and check readiness,
timer ownership and caps again. Never overlap this layout with compact
mode or run a second scheduler. A grouped process restart affects both
owners. The production default remains compact.

### Vote workload across grouping and rollback

The roles lab sends 32 distinct webhook updates over four concurrent streams
before binding a bot-managed poll. Game must drain the buffer without another
webhook. The lab then replays all 32 updates. Each final option, watermark,
first receipt time and single revision must agree. Each phase has a separate
poll, update range and set of players on the same disposable database.

One local run with a single Gateway and mock providers measured the following
immediately after intake. The last column covers intake through replay.

| Phase | Intake p95 ms | Replay p95 ms | RSS MiB | Pool connections | Pool wait ms during intake | Budget attempts / PandaScore row delta |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Independent | 8.4 | 1.4 | 231.2 | 25 | 11.5 | 0 / 0 |
| Grouped | 2.3 | 1.3 | 173.6 | 23 | 0 | 0 / 0 |
| Restored | 1.6 | 1.5 | 229.2 | 25 | 0 | 0 / 0 |

RSS sums the database-backed Go processes and can double count shared pages.
Media, PostgreSQL and the mock are excluded. Pool wait sums successful
acquisitions that waited on an empty pool. Ledger deltas include background
activity and can reflect expiry. HTTP timings end at acknowledgement.
Process age and warmed caches differ between phases. Repeat on the target
hardware with representative matches and provider traffic before sizing pools
or drawing conclusions about latency, throughput or quota savings.
