# Cybersport Predictor

Telegram: [@cybersport_predictor_bot](https://t.me/cybersport_predictor_bot).

*[Читать по-русски](README.ru.md)*

A Telegram bot that runs **non-anonymous** match-outcome prediction polls for CS2 and Dota 2 in group chats — everyone in the
chat can see who called it right. Matches and results come from PandaScore. Every chat is its own isolated world:
its own subscriptions, settings, leaderboard, and medals, with zero bleed-over between chats.

**The core loop:** a match gets scheduled → the bot posts a poll → people vote before it starts → once it's over,
everyone gets scored and ranked. Everything else in this repo exists to make that loop pleasant to use and safe to
run unattended for months.

## At a glance

- **Private dashboard.** Use Matches for the schedule and Predictions to find open polls and saved picks.
  Profile includes personal statistics and competitions. Settings contains help and administration.
  When the profile shows a group name, Results, History and Insights open for that group.
  A group without records shows an empty view. To combine records, open **Profile → Results → All chats**
  and select a period. Back returns to the month list or the shortcut that opened the report.
- **Group dashboard.** Open `/menu` to see up to two matches. Rankings opens the top five.
  Detailed rankings show five entries per page. Switching between points and odds keeps the selected period and game. In a private chat, your position appears separately if it falls outside the current page.
  From a group tournament ranking, **My matches** and the participant picker open in private chat. The bot checks membership again. Match history shows five completed matches per page, up to 200 per participant and tournament.
  Tournaments shows group subscriptions. From a tournament leaderboard, Back returns to the tournament card and then to the original list page.
  Confirming a moderator invitation twice returns the same link with its original expiry. A used, revoked or expired invitation requires a fresh confirmation.
  In private group management, tournament administrators can enable separate final standings for CS2 and Dota 2 before the first scoring match. The local schedule must identify a single final and a known start for each scoring match. The preview shows the deadline, match count and stage scope. Playoffs include both brackets. CS2 also includes Stage 3 if present. Group matches and qualifiers stay outside this table. Disabling them resets their layout. Layout changes affect future posts and leave points intact.
  Results shows the latest five settled matches from that group. Profile opens a private conversation.

- **Message-editing UI.** Tapping through a menu rewrites the same message instead of spamming new ones; a Back
  button is always there. Small confirmations (toggling a setting, subscribing) answer with a popup toast, not a
  new chat line.
- **Group management in private messages.** The bot checks current access before listing groups.
  Each panel stays bound to its own group. A stale button offers a way back and keeps
  your other panel intact. Only the person who taps a restricted group button sees the warning.
  If Telegram is slow to verify access, `/start` opens your personal dashboard. Use `/admin`
  in a private message to check your access again.
- **Group standings in private messages.** Open a leaderboard in DM from the group statistics screen.
  The bot checks your membership before showing it.

- **Telegram leaderboards** show five entries per page. Filter by month, year, all time or tournament.
  In private, your position appears separately when you are outside the visible page.
  Arrows show changes since the previous period.
- **The Mini App** opens from the persistent **Mini App** button in a private chat. Matches shows unanswered polls, saved picks and
  the schedule. Results includes your history, comparisons and competitions. Insights covers
  form, games and teams. Menu leads to tools and help. Open Profile from the header.
  The server checks Telegram launch data and group access. Before opening a live poll,
  the app checks access and the deadline again. If the match moved or started early,
  the app refreshes the list.
  See [Mini App access](docs/miniapp/SECURITY.md).
- **Notifications have individual switches** — chat membership alerts default to on; other notices are opt-in — nudges, recaps, digests and other alerts stay silent until
  asked for. Direct replies to something you just did (a poll result, an unsubscribe confirmation) are not
  switchable — a reply nobody receives is a broken command, not a quiet one.
- Reminders, match results, tournament notices and operator alerts get a two-minute head start in the delivery queue. Older background messages catch up, and ready messages for the same recipient keep their order.
- **Personal stats**: current streak, best streak ever, form over the last 10 predictions, per-team accuracy, and a
  30-day trend comparison.
- **Result notifications** default to standard. Detailed adds vote totals and map scores. Compact updates an hourly post and minimal updates a daily post. A post covers up to six matches in one tournament and topic, in local time. Corrections stay with their original results. Split finals and messages with an AI forecast remain separate. Individual notifications still require an opt-in.
- **AI forecasts** become available in the Mini App once the poll closes. With AI enabled, the match result includes the predicted score and explanation in a spoiler or collapsed section. This also applies to photo and animation captions, folded standings and split finals.
- **Tournament results** can use the existing layout, show the full standings, show five leaders with a full-ranking button, or use compact text for three leaders. This setting is separate from the table after each match and keeps collapsed lists private until expanded.
- **Monthly/yearly digests** are due at 20:00 local time on the first day of the next month. January 1 includes one year-end wrap
  with six awards. Scheduled through the outbox, with retries and per-chat notification switches.
- **CS2 team crests and flags.** The root operator selects the crest source for the whole deployment
  in System tools. Each group chooses its flag source under `Chat settings → Language and appearance`.
  Missing HLTV data falls back to the match provider.
- **Team-data enrichment** (Valve Regional Standings, optionally HLTV ranking) is context only
  — PandaScore alone is the source of truth for events, matches, and results. Providers are swappable with a
  circuit breaker: a failing one is skipped with exponentially growing cooldown.
- The record beside each team covers the current tournament. The poll description uses up to ten completed series per team
  and ten meetings between the two teams from the local history of that game.
  The figures show wins and losses, with draws listed separately. A dash
  preserves the position of a team with no history.
- **Optional [odds and rankings](docs/ODDS_MODES.md)** are enabled per group.
  Under **Odds and rankings**, independently enable a CS2 model preview and
  provider prices in Telegram and the Mini App. Both are off by default. A
  separate opt-in sends missing market prices once if they arrive before the
  poll closes. Market prices have no effect on points.
  The bot does not guess links between PandaScore teams and HLTV pages.

<details>
<summary>More features (moderators, unsubscribe flow, tournament search, settings sync, change log, Topics, ops
infrastructure)</summary>

- **A change log per chat** — who changed the language, timezone, tier filter, subscribed, unsubscribed, or became
  a moderator, and when. `Chat settings → Access and activity → Recent changes`.
- **Copy settings from the private panel.** Choose a language, time zone or tournament tier filter.
  Check the list of groups before applying. Each group requires settings permission. The bot checks
  again on confirmation. A changed value, name or set of eligible groups requires a new review.
- **Settings in the Mini App.** Profile → Personal settings opens your preferences. Profile → Administration →
  Chat settings lists groups you can edit. Losing access removes that group's form and draft.
  Use **Try again** on the profile or settings screen after a connection failure.
  Returning to a screen refreshes the data without replaying previous actions.

- **Your own display name** for leaderboards, independent of your real Telegram name — `Settings → ✏️ My name in results`, one-tap reset back to your Telegram name.
- Private search prompts for tournaments, teams and players name the selected group. Replies use the group from the original message and check permissions again. Reopen search if Telegram no longer includes the original keyboard.

- **My tournaments** lists active subscriptions first, ten per page. Returning from a tournament
  restores the page. Managers with tournament permission can review finished events in private
  and confirm cleanup across all pages. If the selection changes or a subscription is renewed,
  the bot asks you to review the updated list. It rechecks match and settlement status before removal.
  Prediction history and points stay intact. Search includes tier badges (🌟 S, ⭐ A, 🔹 other). `/events top` restricts
  to S/A, `/events all` searches everything. New S/A tournaments are offered to unsubscribed chats that enabled new-tournament notifications.
- **Message cards and optional animations** — transparent team emblems, native result media, annual finalist cards and the gold Player of the Year statuette; settings in the bot and Mini App. Static images are on by default for upcoming matches, results, the first points page, visible tournament standings, monthly and yearly digests, annual ballot outcomes and milestone notices. Managers can enable three-second animations or private interactive widgets. See [message cards](docs/message-cards.md).
- **Corrected tournament standings** update the automatic post in the same chat and topic when the bot has its Telegram message ID. The bot checks the group's recap preference again after quiet hours. A requested replay is a separate copy.
- **Polls** support BO1/BO2/BO3/BO5 plus arbitrary formats, close on schedule or the moment a match goes live
  (whichever first), follow reschedules, and void outright on cancellation/forfeit. Fully idempotent against
  duplicate webhook deliveries and duplicate results.
- **Moderator invitations.** Telegram administrators and owners can choose permissions for a participant
  or create a single-use invitation valid for 72 hours. The bot checks the recipient's membership and
  the creator's current role on preview and acceptance. The original group can revoke the link.
  Saving the grant and claiming the link succeed or roll back together.

- **Moderator permissions** apply to bot commands, buttons and the Mini App. Tournament managers
  handle subscriptions, event topics and final standings. Match managers control group follows for
  teams and players. Group settings cover the default topic and games. Administrative statistics
  include the change log and final standings diagnostics. Telegram administrators manage moderator grants
  and run initial setup polls.
- **Unsubscribing or turning off a game** requires approval from another manager with the same
  permission. The bot contacts eligible managers by DM. If none are reachable, the requester can
  confirm again. Requests last 24 hours and can be withdrawn. Reopening one keeps the same deadline.
  A renewed subscription needs a fresh approval. Each enabled game keeps its own auto-subscribe
  setting when you change another game. Turning a game off clears that game's preference.
  Bulk cleanup only removes finished tournaments.
- **Telegram Topics** are supported (chat-wide default + per-tournament override), plus the operational basics:
  transactional outbox, PostgreSQL advisory locks, structured JSON logs, health checks, Prometheus metrics, a
  retention job with per-table TTLs, and Bot API calls that self-throttle against Telegram's rate limits.

</details>

## Follows, chat housekeeping and support

- In private chat, open **Games and tournaments** in group management and select a team or player. Confirm the follow on its card. Mode changes apply to new matches. Unfollowing stops tracking immediately and keeps past predictions. Search uses the stored catalogue;
  it cannot discover a player or team the providers have never supplied. Player matches follow their current team.
- Each follow has two modes: **matches only**, or **matches + tournament offers**. Both send ordinary prediction
  polls without needing a tournament subscription. Offers also require the chat's team/player notification switch.
  Overlapping tournament/team/player subscriptions reuse one poll per match and chat.
- Open the standings from a follow card to see the **calendar-year** standings. The match association preserves the player's
  team at that match; a later transfer does not rewrite history. “Follow expert” requires at least 10 settled
  predictions for the year and is separate from the six general annual awards.
- Chat settings choose **5 / 10 / 15 / all** participants for post-match standings; the default is 5.
  This does not change the full leaderboard's pagination.
- Every 10 minutes the bot checks personal and group menus. It tries to delete each menu
  47 hours after creation. Past Telegram's deletion window, it closes the menu in place.
  If a media card rejects the text edit, the bot removes only its buttons. Automatic polls,
  topic schedules and result notices stay in the chat.
- Removed or deleted groups become inactive. Undeliverable messages for those chats are discarded; retryable
  failures stay in **System → Undelivered messages**, where operators can retry them.
- **System → Alerts → Chat joins and removals** controls membership notifications for each configured operator;
  this category defaults to on. Promotions/demotions and private-chat blocks do not produce group membership alerts.
- CS2 rank lines show movement since the previous measurement: `#5 ↑2`, `#8 ↓3`, `#4`.
  A first measurement has no delta; a same-date correction does not replace the comparison baseline.
- Voluntary support is in **Mini App → Profile → Support the bot**.
  The app creates a Telegram Stars invoice (`XTR`); the bot has no separate donation button.
  Bot and Mini App copy, including payment metadata, support **Russian and English**.

See [documentation index](docs/README.md), [Mini App/API reference](docs/miniapp/README.md),
[configuration](docs/CONFIGURATION.md) and [database notes](docs/DATABASE.md).

## How the UI is put together

A few rules run through every screen, some learned the hard way:

- **Progressive disclosure.** A list exists to pick *one* thing, not to expose every action on every row — e.g.
  "My tournaments" lists tournaments; stats/unsubscribe/Topic-binding live one tap deeper, on that tournament's
  own card.
- **A setting's value lives on its own button.** `Language: English`, `Timezone: Europe/Moscow` — the current
  state sits on the button you'd tap to change it, never duplicated above the keyboard.
- **State reads as an outcome, not a toggle** — `Tournaments: S/A only` vs `Tournaments: all`, not a bare on/off.
- **Density matches the question being answered.** A leaderboard answers "who's ahead"; the schedule answers
  "what's next"; personal stats answers "how am I doing." Anything outside that question moves one screen deeper.
- **The schedule groups the way a human would** — nearest matches bucketed by tournament and local date, a small
  status dot (🔴 live, ✅ finished, ❌ cancelled, ⏸ postponed) instead of making you read timestamps.

## The stack

Go 1.27.1 · PostgreSQL 17 · [pgx](https://github.com/jackc/pgx) (no ORM) · [goose](https://github.com/pressly/goose)
migrations · standard library `net/http` (no web framework) ·
[Prometheus client_golang](https://github.com/prometheus/client_golang) ·
[testcontainers-go](https://github.com/testcontainers/testcontainers-go) for integration tests against a real
Postgres.

Builds with Docker and a handful of shell scripts. Getting it onto a server is Ansible's job — see
[Deploying](#deploying).

Everyone starts on the same personal screen. An open pick leads directly to the original group poll.
Managers can open Administration to choose a group. Tournament subscriptions and team follows
have separate entries. Telegram and the Mini App share the same six settings sections.
Private command hints contain personal shortcuts; operator tools stay in the role-gated system panel.
The private menu opens the configured Mini App directly. When the application has no Mini App URL,
it restores the command menu. Slash commands remain available in either mode.
Group members see `/menu`, `/stats`, and `/help`; Telegram admins also see `/schedule`, `/topic`, `/moderator` and `/survey_result`.
Other group management actions are available through the menu. The bot verifies its
identity before serving requests and refreshes scoped hints in the background. It
also removes legacy default hints. A transient identity lookup failure gets up to
three retries within 35 seconds. Message sends keep their own delivery policy.
`/settings` opens personal preferences, while `/stats` opens results by period.

Group notification settings offer **Pin polls until the match result**, off by default.
The bot needs administrator permission to pin messages. New polls are pinned silently,
stay pinned when voting closes, and are individually unpinned after result delivery or cancellation.
Pin/unpin failures are logged without blocking polls or results. Disabling the option stops new pins;
existing poll pins are still removed on results or cancellation. Enabling it applies to new polls.
**Hide results until voting closes** is off by default. Poll images are configured separately.
The bot renders cards locally and uploads them with the poll. The Mini App can preview match cards.

Telegram menus use ephemeral commands for `/menu` and `/help` in groups. The personal result button
opens a private overlay; ephemeral screens and charts stay visible only to their recipient.
Public result posts remain durable. Reopen retired menus with `/menu`. Existing prediction polls keep their votes.
Leaderboards, match/tournament results and digests use native rich tables and expandable details.
Dates use Telegram's native time entities with readable fallback text; prompts include a Back button.

The Mini App's **Menu** tab runs the same personal, group-management and operator actions as the bot,
with Telegram launch authentication and the existing permission guards. It renders screens in the app,
without sending those screens to the user's DM or marking that DM reachable. Operator tools stay gated.
Search replies retain their selected group across tabs. Moderator assignment, subscriptions, audit history,
and tournament topic bindings are accessible here; topic bindings accept a topic ID (zero clears it).
Personal name/timezone, quiet hours, publication timing and all chat notification switches are also
editable directly in the native settings screen.
Dota 2 forecast history uses confirmed game winners by team ID and optional
durations from the complete series revision available before the prediction.
Kills are never a substitute for game wins. Missing game details leave the
series result available and do not trigger extra requests.

Personal points efficiency divides awarded points by the sum of exact-score awards
for the same settled picks in the selected sample (up to 500 latest predictions).
Each poll uses its own points scale. A miss contributes zero points and its full
possible award. Pending settlements and recounts do not contribute. The percentage
is separate from outcome accuracy, odds balance and official standings.

The four main tabs are Matches, Results, Insights and Menu. Open Profile in the header.
Choose a game or chat where applicable. Period selection belongs to Results. Back dismisses
an open sheet first. In embedded menus it follows the return action supplied by the server.
A previous write or confirmation is never replayed to reconstruct the screen.


Group welcome links open game selection, tournament setup, help or the setup poll draft in private. Opening a draft never publishes a poll.

In Telegram, use **Settings → Administration** or `/admin` in private. A single managed group
opens directly for non-operators. The seven sections are Games and tournaments, Predictions,
Appearance, Notifications, Surveys, Access and Advanced. Visibility depends on permissions.
In the Mini App, unrelated saves
preserve per-group drafts and expanded sections. Losing access removes that group's form
and its drafts. Approval, if enabled, can be requested directly from the app.

Match publication is deferred by default for existing and new groups. Turn off
**Publish matches a day before the tournament** in group settings to restore immediate publication.
With the notice enabled, polls normally wait for delivery. When the first match is 30 minutes
away or closer, a delayed notice is skipped and no longer blocks eligible polls.
Before sending a delayed notice the bot checks the subscription, game and topic, then
rebuilds the message with the current opening matches in the group’s time zone.
If the tournament has moved outside the notice window, it checks again within 30 minutes.
With notices disabled, polls open within 24 hours of the
first match. Late subscriptions and running tournaments can receive polls immediately.
Already published polls are preserved. `EVENT_EVE_LEAD` still controls the notice's own lead time.

## How it's organized

Hexagonal-ish, wired by hand — no DI framework, `cmd/bot/main.go` just constructs everything.

```text
cmd/bot                      composition root (main.go)
internal/domain/competition  events, teams, matches, series formats, scores
internal/domain/chat         chat settings, Topics, authorization
internal/domain/subscription tournament, team and player follows
internal/domain/donation     Stars invoices, checkout and receipts
internal/domain/prediction   polls and mutable votes
internal/domain/scoring      point awards, dense ranking, leaderboards, medals
internal/platform/common     shared identifiers and infrastructure ports
internal/adapter/postgres    pgx-backed port implementations, plus migrations
internal/adapter/pandascore  the external tournament/match catalog
internal/adapter/telegram    webhook, Bot API client, i18n, the whole localized UI
internal/miniapp             Mini App static assets (served by internal/app/httpapi)
internal/app                 scheduler, outbox dispatcher, metrics
internal/app/httpapi         HTTP router, middleware, health/version/Mini App endpoints
docker                       Dockerfile and Compose manifests, dev and production
```

**Enforced, not just convention:** a test walks the import graph with `go list -deps` — nothing under
`internal/domain/*` may import an adapter or `internal/app`. Everything crosses that boundary through an
interface; notifying the outside world goes through the transactional outbox, never a direct call.

## Running it locally

Needs either Docker, or Go 1.27.1+ with your own PostgreSQL 17.

```bash
cp .env.example .env
# fill in TELEGRAM_BOT_TOKEN, TELEGRAM_WEBHOOK_SECRET, PANDASCORE_TOKEN
make up          # docker/compose.yml — Postgres + the bot, built from your working tree
make logs        # tail the containers
make down        # tear the stack down and drop its volumes
```

`make up` listens on `127.0.0.1:8080` — no public hostname or certificate needed locally. Production uses a
separate Compose file (`docker/compose.prod.yml`) behind Caddy; see [Deploying](#deploying).

Without Docker, against a database you manage yourself:

```bash
go run ./cmd/bot
```

**A live Telegram bot needs a public HTTPS address** — Telegram refuses to deliver updates to `localhost`. Once
you have one, register the webhook:

```bash
curl -X POST "https://api.telegram.org/bot${TELEGRAM_BOT_TOKEN}/setWebhook" \
  -d "url=https://your-host.example/telegram/webhook" \
  -d "secret_token=${TELEGRAM_WEBHOOK_SECRET}" \
  -d 'allowed_updates=["message","callback_query","poll","poll_answer","my_chat_member","pre_checkout_query"]'

curl "https://api.telegram.org/bot${TELEGRAM_BOT_TOKEN}/getWebhookInfo"   # confirm it stuck
```

> The address must be reachable over IPv4 — Telegram
> [does not deliver webhooks over IPv6](https://core.telegram.org/bots/webhooks); an IPv6-only name registers
> successfully and then silently never receives an update. Dual-stack is fine. On a real server this is a one-time
> setup step; repeat registration when the URL, secret, token or allowed update types change.

The app **won't start** without its required secrets (no degraded mode), and `PANDASCORE_TOKEN` specifically must
never reach a client — it's server-side only.

Operators can compare historical opponent strength and tournament venue against
the base model with [the read-only feature audit](docs/OBSERVABILITY.md#prematch-feature-audit).
The default replay evaluates matches 15 minutes before kickoff. Add `--at-poll` to
evaluate each match at the creation of its first eligible Telegram poll.
Both modes use existing observations, make no external requests and leave live odds unchanged.

### Configuration

Every setting is an environment variable with sane defaults in `internal/app/config.go`. Required:
`TELEGRAM_BOT_TOKEN`, `TELEGRAM_WEBHOOK_SECRET`, `PANDASCORE_TOKEN`. Everything else is optional (sync delays,
HTTP timeouts, provider ordering, outbox batch sizes). Defaults: event catalog refreshes hourly
(`SYNC_EVENTS_DELAY_MS=3600000`), matches sync every 3 minutes (`SYNC_MATCHES_DELAY_MS=180000`), digest-timing
check runs every minute (`DIGEST_CHECK_DELAY_MS=60000`).

With the default intervals, tournaments with a published poll receive extra checks
every 45 seconds near kickoff and while playing. These checks pause when provider
capacity is low. If the tournament ends before the full score arrives, the bot keeps
checking for up to 15 minutes at this rate and up to 30 minutes at the regular rate.
Once the score arrives, this extra work stops. The full pass checks all subscribed
tournaments every 30 minutes, including completed events. Setting `SYNC_MATCHES_COLD_INTERVAL_MS=0` keeps one
full pass per configured match interval.

## Result delivery

When the provider marks a match finished, voting closes. Points and results wait
for an explicit score for each team and a valid final score for the series.
A missing value cannot stand in for zero. If a later report is incomplete for
the same match, format and opponents, the bot keeps the last confirmed result.
A complete correction still updates the original post and the standings.

Root operators can open **Administration → System tools → Result delivery** in a private chat.
A one-minute snapshot shows publication and closure gaps, settlement backlog and the time
from the first received score to Telegram's receipt. Open the selected group's review list
to inspect the original polls. The bot checks current management rights on each page.
Inspection never resends messages or changes points. [Troubleshooting](docs/OBSERVABILITY.md#result-delivery).

## Player activity

Root operators can open **Administration → System tools → Player activity** in a private chat.
The report shows players, first predictions, volume, settlement coverage, notification
changes and day 1/7/30 returns. It refreshes every 15 minutes. A reminder still opens the
original poll directly and includes a separate **My matches** button. Direct URL clicks are
invisible to the bot. See [metric definitions](docs/OBSERVABILITY.md#player-activity).

## Finding an open prediction

For independent predictions, open **Profile → Odds contests**. The selected group limits the list in Telegram and the Mini App. Each page shows up to eight matches with their start times. Back from a match restores the list page.

- In a **group**, open `/menu → Matches` and choose a game if prompted. The menu and
  Mini App calendar include tournament, team and player follows for the selected group.
  Membership history starts with the first observed roster after migration 182.
  It records player IDs when the set changes, independently for each team and game.
  A declaration does not prove that a player took part in a particular match.
  Missing, filtered or duplicate provider responses leave the roster intact.
  A shorter PandaScore roster must appear twice with the same player IDs,
  at least one minute and at most 24 hours apart. Regular sync supplies
  both observations. A full roster clears any pending reduction.
  A player follows their current roster. A match appears once even when several follows
  match it. Telegram also shows games in progress. Up to three buttons below the schedule
  link to open polls among the displayed matches, ordered by closing
  time. The buttons show the deadline in the group time zone. The menu, topic schedule,
  and Mini App keep the teams in the order shown in the published poll. After a schedule
  change, voting links disappear until the poll deadline matches the new start time.
  A change of opponent also hides the link. Calendar exports omit poll links.
- **Rescheduled matches:** the button under the original poll shows the new start in
  the group time zone. Tentative times are marked. If the date is unknown, the button
  says **New time pending**. Tap for a private update. Your vote stays in place.
  The image and description keep the schedule at publication. The bot removes
  the button when voting closes.
- **DM:** open `/start` or `/menu`. The bot looks for the earliest unanswered poll in
  groups where you have voted. It checks current membership before showing the shortcut.
  If a group is unavailable, the bot tries the next closest deadline across up to four groups
  within a short time limit. It rechecks your vote and the time before showing the link.
  The regular menu remains available when no link can be verified.
- **Opt-in reminders** link to the original poll in its topic when possible. Otherwise
  the reminder includes a text hint. The bot queues reminders in a batch per poll, checks live
  membership and rechecks the deadline, notification preference and vote before sending.
  Reminders use the published team order and the latest group name. The bot skips a reminder
  if you leave, vote, or the opponent changes. For bot-managed polls it also checks that the
  group still follows the tournament or a match participant. A postponement without a date
  keeps an unsent reminder eligible for scheduling when the new time is known.

## System settings

In the operator panel, review the number of messages eligible for retry before confirming. The confirmation only applies to that batch. If its contents change, reopen the queue. Unconfirmed surveys and summaries stay on hold for manual review.

Under **Administration → System tools**, root operators can review and confirm changes to Mini App
approval and the team logo source. These settings affect everyone. Disabling approval preserves
previous decisions but stops enforcing denials at the next access check.

## Setting up a group by vote

1. In a DM, open `/admin`. If prompted, select a group, then open **Surveys → Setup polls**.
   In the Mini App, open **Profile → Administration → Chat settings**, select the group if prompted,
   then open **Polls → Setup polls**. A current Telegram group administrator is required.
2. Select any of the 13 questions across the three sections. Choices are kept across
   sections. Tap **Review selection** and check the
   group, default topic and options. Refresh the preview if the topic or questions change.
3. Choose **Launch polls**. The confirmation shows how many questions were queued
   and how many were skipped. Before each post the bot rechecks the Telegram admin's
   role, the group language and the target topic. If any change invalidates the
   preview, a current admin can queue the unsent questions again. Initial setup
   skips questions already posted in the group.
4. Each anonymous poll runs for 24 hours from publication. The question about data
   for predictions allows multiple answers. The bot posts option counts in the same
   topic after closing.

Open **Setup polls → History and results** in a private admin session to see
open deadlines and saved results. Admin rights are checked on each page. The
original poll and its summary have separate links when available. The bot hides
counts until the poll closes and keeps archived results without reposting them.
If Telegram sends inconsistent totals or the options no longer match, the history
shows the reason. A verified result can still arrive later.

If Telegram may have accepted a settings poll or a results summary but the
receipt is missing, **Review deliveries** appears in this private view. Check the
group and topic shown. If you see the bot's original message, reply to it with
`/survey_result`. For a poll this restores tracking, and for a summary it restores
the link to the posted results. If the message is definitely missing, a Telegram
admin can retry just that delivery five minutes after the attempt. The general
queue retry skips these messages.

In the Mini App, tap **Change pick** to open the original Telegram poll before
voting closes. If you cannot choose a different score directly, retract your
vote in the poll menu and pick again. Each match counts one identified answer.
Retracting a vote without choosing another score leaves no pick for that match.
Group setup and annual elections are anonymous.

**Apply decisions manually** in the selected group's settings. To repeat one question,
use `Chat settings → Polls and points → Single group poll` with permission to manage group settings.
Confirm the group, topic and options on the preview. Use a new preview to repeat a
closed question. One confirmation is valid for a day and can queue the question once.
The bot skips the same question when it is queued or already open in that topic.
It checks permissions again at delivery. The 24-hour voting period starts when the
poll is published. An unconfirmed send uses the same review process as
initial setup.

If Telegram has not sent a confirmed result two minutes after a new settings poll
closes, the bot tries to check the original message. A button can appear to copy
`/survey_result`. A Telegram admin can paste the command as a reply to the closed
poll if the summary is missing. Pressing the button only copies the command.
The bot checks the group, message, option order and Telegram totals. A completed poll
does not queue a second summary. If verification fails, the private survey history
shows the reason and the recovery step five minutes after the deadline. An
unverified zero remains pending. See [survey diagnostics](docs/OBSERVABILITY.md#settings-surveys).

### Chat images

New match and Player of the Year polls include a static image by default.
Long lists stay together with their image in a single rich message.
Choose **Static card**, **Animated card** or **No card** in Polls.
Some Telegram clients may open animations as files. If the animation preview
fails, the Mini App shows a static card and keeps your selection. Tap
**Save card appearance** to apply it. Results, rankings and awards
have separate card and animation switches in Cards and animations. Cards default to on and
animations default to off, including personal statistics cards. The static-media migration
switches existing animated polls to photos and turns card motion off for all chats.
It preserves the no-card setting and previously posted messages. Managers can explicitly
enable animations again after the update. Polls and captions keep the original names. Cards use the bundled
Noto Sans CJK fallback for East Asian text without external requests.

When a score changes, the bot updates the original result. If cards have since
been disabled or Telegram rejects the replacement image, the corrected score
appears above the old image with a warning that the image is out of date.

### Holiday greetings

In **Notifications → Alerts and quiet hours → Holiday greetings**, managers can independently
enable New Year (1 January), Christmas (7 January), and Victory Day (9 May).
The same switches are available in the Mini App's chat notification settings.
All three are off by default; notification presets leave these opt-ins unchanged.
Greetings are queued from 10:00 in the chat's time zone and use its current language,
default topic and quiet-hours policy. Each holiday is queued once per chat and year.
The sender rechecks the switch and chat status before delivery and discards a greeting
after its local calendar day has ended. A failed enqueue rolls back the claim so a retry
can deliver the greeting.

### Series scoring

Select `Predictions → Scoring → Series scoring` in the group panel.
Open the group leaderboard’s rules in Telegram to check the scale for new polls.
In the Mini App, expand the points under a match before or after voting. In your
history, open **How points were awarded**. Published polls retain their scoring
rules. If several groups scored the same prediction differently, select one group
to see its scale.

| Format | Exact | Correct outcome, one map off | Correct outcome, two maps off | Wrong outcome |
|---|---:|---:|---:|---:|
| BO5 | 5 | 3 | 1 | 0 |
| BO3 | 3 | 1 | — | 0 |
| BO2, including draws | 2 | — | — | 0 |
| BO1 | 2 | — | — | 0 |

In BO2, a 1–1 pick counts as a draw. It extends an outcome streak only on a draw.
A draw doesn’t count as a victory or a predicted win for either team.
A wrong outcome breaks the streak even if the match or the pick was a draw.

For a **3–0** BO5 result, 3–1 earns 3 points, 3–2 earns 1 and 2–3 earns 0.
Other formats retain standard scoring. See [odds modes](docs/ODDS_MODES.md) for separate odds rules.

### Ties and quiet hours

Group admins can adjust both rules in Telegram or the Mini App. By default, equal points
share a rank. Enable the exact score tie-break in Scoring to rank the player with more
exact predictions higher. Players tied on both counts still share a rank. A tournament
keeps the rule used at completion, including when a result is corrected later.

In Quiet hours, enable silent delivery for immediate posts without sound during the
group's local time window. By default, announcements and digests wait until the window
ends. Match polls still open on time. Private notification preferences are separate.
Choose a preset in Telegram or set both times to the minute in the Mini App.
Both screens show the saved window. A 00:00–07:00 window starts at midnight and
ends when the clock reaches 07:00 in the group’s time zone.

### Corrected results

The bot updates the original result, scorecard and standings when a settled score changes.
The post is marked **Result corrected**. A score updated before its first delivery produces
a single final result. For old posts without a saved Telegram message ID or targets that
Telegram explicitly reports as uneditable, a marked replacement is sent. The stored reference
belongs to one poll, chat and topic and contains no player names, votes or message text.

## Using it day to day

| Where | Command / action | What happens |
|---|---|---|
| Group | `/menu` | Opens the main menu |
| Group | `/events Cologne` (`top`/`all` variants) | Search and subscribe. In a DM, open `/admin`, select the group and open **Games and tournaments → Tournaments → Add tournament**. Choose a game if prompted, then **Search by name**. The search excludes existing subscriptions. |
| Group | `/stats` | Latest month/year with data, all-time, per-tournament, a period picker for older data |
| Group | `/timezone Europe/Moscow` | Sets the chat's timezone (managers only) — or `Chat settings → Delivery and time → Timezone` for 8 common zones one tap away |
| Group | `/schedule` · `/schedule off` | Managers start or stop one shared list of up to six open polls in this topic. Members can refresh it. The bot edits only the original post and respects card preferences. Personal statistics and administration open in private after a fresh access check. |
| Group | `/topic here` | Binds the current Topic as the chat's default (managers only) |
| Group panel in DM | `Chat settings → Access → Moderators` | Telegram admins choose permissions and confirm removal in the panel. Reply with `/moderator add` to grant a new moderator full bot permissions. Repeating the command keeps any existing permissions. Use `/moderator remove` to revoke access immediately |
| DM | `/start`, `/menu` | Opens your personal dashboard or the administration hub, depending on your role |
| DM | `/league` | This group’s monthly league, qualification, division changes and archive. Top five plus your position if ranked below fifth. Back returns to your profile or the original predictions page. |
| DM | `/teams` · `/teams <name>` | Personal favorites, a team’s group leaderboard and reminder filters. |
| DM | `/records` | All-time records in one group. Request a separate card without names or a group title to forward yourself. |
| DM | `/weekly` | Weekly goals, badges and previous weeks, starting each Monday in the group time zone. |
| DM | `/duels` | **Profile → Duels**. Pick a group-local day, tournament or a subset of the next 12 open polls. Copy a private link and share it with one group member. The first other member who confirms before the first deadline (at most 24 hours) takes the seat. The sender can revoke an unused link. Back from a duel returns to the same history page. |
| DM | `/today` | **Predictions** opens the next unanswered polls first, then your pending predictions and the latest results. Switch groups or open the Mini App. After a poll closes, see who had a strict majority of outcome picks, including draws, and how many chose your score. The Mini App includes this comparison in active picks and single-group history. Rank movement compares all-time places with the start of your local day. |
| DM | `/stats` | Opens your results across every group you've voted in — all-time/yearly/monthly/per-chat. Votes in different chats count separately; a tournament tracked by two of your chats counts once toward your combined numbers. |
| DM | `Insights` | Streaks, form, accuracy and trends. The Mini App also has an Insights tab |
| DM | Notifications toggle | Personal reminders and result recaps, off by default |
| Any | Unsubscribe | Needs the second confirmation described above, except the bulk "clean up finished tournaments" flow |

**My teams** is available from Profile, Predictions and Notifications in a DM, and through the schedule, profile and settings in the Mini App. Returning from a team card in Telegram keeps your list page. Saving a team adds it to your personal schedule, including the calendar export. A match involving two favorites appears once. Group follows are managed separately by the group’s managers. Results use scored, closed polls, including draws. Your own place is shown even outside the top five.

Reminders remain opt-in for previously active players. Choose all matches, favorites only or off. With no favorites the favorites-only filter sends nothing. Both queueing and delivery check the current favorite list. A global reminder switch preserves the chosen filter.

**Analytics** includes a 70-day calendar of settled predictions by match date. Select a day for picks and points.
Choosing a group shows daily rank with its configured tie rule, using the full opening balance and that group’s time zone.
Across chats the calendar uses your own time zone and counts each poll you answered. Records in the calendar respect the game filter.
The group card covers all games. Sharing uses a local PNG, without automatic posts or public links.

In **Results → AI forecast quality**, the outcome, exact score and confidence
statistics count each match once. Points use the rules saved in each poll
you and the AI entered on time. For a match played in multiple groups,
the screen shows the number of contributing polls.

**Results → Compare predictions** compares your picks in one group with other players,
the majority, the AI and the internal model. Select a period in Results, then pick a game
and format. The first table uses matches shared by all four forecasts. Head to head
uses each pair's own overlap. Each table shows its sample size and the share of correct
outcomes and exact scores. A majority requires more than half of at least two votes for
one outcome, including yours. The model panel shows errors and calibration only for
complete probability distributions recorded before the deadline.

**Results → Playoff rounds** lets you select a tournament and filter its bracket by round.
In a group, **Vote** and **Change pick** open the original Telegram poll until its deadline.
The combined view shows your latest pick per match and never links to a group's poll.
Scores, zero-point picks and corrections appear once settled.

Pick the champion and the other finalist from confirmed playoff teams before
the first playoff match. The same private pair is used across chats. A saved
deadline can move earlier but cannot be extended. If a corrected start precedes
your pick, the app keeps it and excludes it from grading. A single completed,
decisive final determines the winner and how many finalists you got right.
Corrections update this personal result. No points are added to group standings.

Operators can run `bot backfill-playoffs` to preview missing round labels for up to
2,000 matches in completed tournaments. Add `--apply` to fill verified empty slots.
Both modes use the ordinary provider request budget. Neither changes results, votes or points.

In the Mini App, open **Results → Duels, league and challenges**.
The group league follows local calendar months. Qualify with three or more
predictions covering at least half the eligible matches since joining.
Rating is (correct outcomes + 2) / (picks + 4) across scoring modes.
After a month, the top third of qualifiers move up one level and the
bottom third move down, rounding each band down. Levels run from bronze
to gold. Ties across a cutoff and unqualified players keep their level.
Corrections update the archive and subsequent levels.

Weekly badges are cosmetic. Make five picks, reach 60% accuracy over
five or more predictions, call an underdog win, get three outcomes right
in a row and play both games. Underdogs use the lower sum of reciprocal
odds for a side to win, with a complete line captured before the deadline.

Duels use the original group polls. If a match moves, starts early or
loses its subscription, the accepted duel stays in history. Its voting
link and deadline disappear until the poll is available again. The Mini
App also checks deadlines on tap, including after a pause.
Both picks appear only after closure.
The duel sums settled points, counts missed picks as zero and follows
corrections and cancellations without awarding extra leaderboard points.
Day and tournament duels also include newly published polls. Reopen
**Duels** to see your invitations and head-to-head history.

Opted-in chats receive the monthly top three and the year-to-date top three through the end
of that month. The January 1 post includes December, the year and six yearly awards.
A missed run can recover through the seventh day. Matches still running or awaiting scoring
can delay the first post by up to another day. Later settlements update the original report.
Each chat can open the full standings with the buttons under the digest.

## The Makefile

`make help` lists every target. The ones you'll actually reach for:

```bash
make build             # build the binary into bin/
make run               # run locally, picking up .env
make test              # unit tests
make test-integration  # real Postgres via testcontainers-go — needs Docker
make check             # fmt-check + lint (including govet) + test — same as CI
make cover             # unit tests with coverage → coverage.html
make up / make down    # bring the local stack up or down
make lint              # golangci-lint, downloaded on demand
```

## Tests

```bash
go vet ./...
go test ./...
go test -tags integration ./...   # real Postgres via testcontainers-go
```

Unit tests cover scoring/format business rules, changed votes, permission checks, dense ranking, PandaScore's
mapping layer, the Telegram client's retry behavior (`retry_after` on 429s), settlement/event-completion
orchestration, advisory locks (a genuine mutual-exclusion test against a real Postgres, not a mock), the
claim/release idempotency pattern, subscription soft-deletes, and the module boundary itself. The integration
suite spins up a real Postgres 17, runs every migration through goose, and walks poll → vote → scoring →
leaderboard → medal end to end.

`golangci-lint` (`.golangci.yml`) adds `gosec`, `bodyclose`, `unconvert`, `unparam`, `misspell`, and `gocyclo` (complexity threshold 15) to its default
set.

## Keeping an eye on it in production

- `GET /healthz/live` — is the process alive.
- `GET /healthz/ready` — database reachable (real `Ping`) + every configured data provider answering recently
  enough; `503` otherwise.
- `GET /metrics` — Prometheus surface: `competition_sync_runs_total`, `competition_sync_entities`,
  `competition_provider_calls_total` (with a `circuit_open` label), `competition_provider_latency_seconds`,
  `prediction_polls_total`, `outbox_events_total`, `http_requests_total`, `http_request_duration_seconds`,
  `http_panics_recovered_total`.
- A minute sweep restores missing settlement jobs for published, non-cancelled polls with a final score and
  matching teams. Retries take one match at a time, yield to deadline checks and preserve active claims.
  Check `bot_database_state` for `settlement_missing_job`, `settlement_manual_review`, `poll_overdue_close`
  and `finished_event_missing_result`. Investigate unmatched teams before approving a provider alias.
  Operation metrics separate snapshot lock time, busy settlement locks and retries deferred by deadlines.
  Deadline requests run outside the write lock. Each response is checked against the current match version
  and open poll. During dense schedules, one closed match waiting at least one minute can advance per
  retry pass, with a one-second budget. The ordinary poll closure job runs independently.
  `result_delivery_p95_seconds_24h` measures first settlements from observed score to Telegram receipt,
  including quiet-hour delays. Check `result_delivery_samples_24h` for the number of retained deliveries.
  Corrections and messages without a receipt are excluded. The alert needs at least 20 samples.
- Once a minute an independent sweep checks upcoming matches in the next 30 minutes and polls waiting
  for odds. It rechecks active subscriptions, game, teams, topic and schedule, then retries eligible
  drafts through the normal delivery lock. A retry uses the current points mode until first publication.
  Monitor `poll_publication_missing_10m` for missing polls and compare `poll_published_late_24h` with
  `poll_published_24h` for confirmed sends. The latter exclude cancellations and legacy unknown timestamps.
- `GET /version` — version/commit/build time, injected via `-ldflags` at build time (`dev`/`unknown` on a bare
  `go run`).
- Docker's `HEALTHCHECK` polls `/healthz/live`; production waits on `/healthz/ready` (needs migrations to have run
  and the database genuinely answering, not just the process having started).
- The bot writes structured JSON to stdout. Log records contain operation descriptions, release metadata,
  selected aggregate counts, durations and error categories. Telegram identifiers, webhook URLs, raw
  provider errors, request data and unstructured dependency output are omitted even at debug level.
- The dispatcher and provider sync store error categories. Operator views and webhook alerts
  also filter older failures before display. HTTP and Telegram status codes remain visible.
- Graceful shutdown on SIGINT/SIGTERM: stop new requests → wait for background jobs (sync, outbox) to finish →
  close the database pool.
- A 429 from the Bot API retries automatically (up to 3×, honoring `retry_after`, capped at 30s) — never a plain
  transport timeout, so nothing risks sending twice.

Migrations live in `internal/adapter/postgres/migrations/`, run through goose on startup, one per transaction.
One-way by design — nothing rolls back automatically.

[Standalone migrations and HA preparation](docs/HA.md)

## Building the image

```bash
make docker-build   # linux/amd64 only
```

`docker/Dockerfile` needs BuildKit (`RUN --mount` for build caches and an optional build secret). Docker Desktop
and GitHub's runners have buildx by default; elsewhere install the plugin or the build silently falls back to the
classic builder, which doesn't understand `RUN --mount`.

Secrets reach the build only through `--secret`, never `ARG`/`ENV` (both get baked into image history):

```bash
docker buildx build --secret id=netrc,src="$HOME/.netrc" -f docker/Dockerfile .
```

The file is mounted into a tmpfs for one `RUN` step and never becomes part of a layer; skip the flag and it's
simply not there.

Only `cmd/` and `internal/` (explicitly named in `COPY`) make it into the image — no `COPY . .` anywhere.
`docker/Dockerfile.dockerignore` is an allow-list on purpose, so a stray new file doesn't silently ship.

## Deploying

- Merging to `main` triggers `release.yml`: publishes an image to GHCR and cuts a release tag if the merge
  warrants one (`feat`/`fix`/`perf`/`revert`/breaking — a pure `chore`/`docs` merge publishes nothing).
- Installing a release is a **separate, manual** step: `deploy.yml`, given a `vMAJOR.MINOR.PATCH` tag.
- The deploy itself is Ansible from GitHub Actions: automation code comes from the default branch, but
  Compose/Caddy config comes from the *tagged release*; the tag resolves to a GHCR image digest and its signature
  is verified (keyless `cosign`, checked against `release.yml`'s exact identity — a signature from any other
  workflow/repo is rejected, even under the same tag name). No git checkout ever happens on the target server.
  Before changing anything, Ansible takes and verifies a config backup — a failed backup stops the deploy. A
  failed health check after the new release comes up triggers an automatic rollback.
- The target VM must already exist, reachable over SSH as a scoped-down `cs2deploy` account with passwordless
  `sudo` limited to the `cs2predictor` service account — never real root. (An older, stricter access model has a
  one-time `ansible/bootstrap.yml` migration.) VM provisioning (Docker, the service account, directory layout)
  happens outside this repo before the first deploy. After successful pull request CI, `preflight.yml` runs from
  the default branch and checks SSH, sudo, Python and Docker without executing code from the pull request.
- The server's `.env` is assembled by `deploy.yml` itself, every run, from five GitHub `production` environment
  values (`POSTGRES_PASSWORD`, `TELEGRAM_BOT_TOKEN`, `TELEGRAM_WEBHOOK_SECRET`, `PANDASCORE_TOKEN` as secrets,
  `CADDY_DOMAIN` as a plain variable) — miss one and the deploy refuses to run. Registering the Telegram webhook is
  a separate, optional, manual job, needed on the first install and when the token, domain, secret or allowed update types change.
- A failed deploy can DM the bot's administrators directly — set `DEPLOY_NOTIFY_CHAT_IDS` (comma-separated
  Telegram numeric IDs) as a GitHub environment variable; unset means silent. The same list doubles as the root
  operator list for `/team_matches` (the ranking team-identity review queue) — those IDs can run
  `/team_match_admin` to delegate reviewer access, and are the only ones allowed to run `/provider_status` (DM-only
  health screen for every configured data source: PandaScore, VRS, HLTV, OpenDota).

A successful ranking refresh also closes pending identity reviews when the feed's name already has
one unambiguous mapping to a PandaScore team. It records that team as the resolution without changing
the mapping or anyone's review responses. Conflicting identities, ranking-only catalogue entries,
other feeds, rejected reviews and already confirmed decisions remain unchanged. An older ranking
snapshot cannot resolve a review.

All of this — exact GitHub secrets/variables, least-privilege sudo, image signing, backup/restore, the full
Ansible role breakdown — is documented in depth in [ansible/README.md](ansible/README.md). This section is the
tour; that one's the reference manual.

### Mini App API

**Predictions** starts with the nearest unanswered poll in a group where you have
participated and still belong. Expand the list to see more. Links lead directly to
Telegram, including the original topic. The time shown uses the device time zone.
The section disappears when there are no eligible polls.

Each saved pick shows the group and tournament. After checking membership, the bot
reads saved picks and unanswered polls together so a vote change cannot put one
poll in both lists. When the start time changes or disappears, the old deadline
and the action to change the pick disappear too. Group comparisons and AI picks
become visible once the poll is confirmed closed.

The overview loads the dashboard, active picks and recent results in parallel. On return it
rechecks access, preserves unsaved fields and refreshes the current screen without resubmitting
changes. Live picks and annual ballots require current chat membership. Your own past results
and awards remain in your history.

In Awards, the chat and game filters apply to predictions, accuracy, points and
tournament medals. Player of the Year covers all games in a group. Switching
groups rechecks access to ballot links. You can retry failed reads. The
overall progress summary appears once both medals and annual awards load.

`GET /api/miniapp/v1/teams?game=<cs2|dota2>&logos=<provider|hltv>` returns the game's teams with their crests,
collected by the match sync (PandaScore, every game) and the weekly ranking fetch (HLTV, Counter-Strike). Carries
no personal data, so it's cacheable and needs no `initData` handshake. Image URLs point to the bot’s local cache — see [team logos](docs/miniapp/TEAM_LOGOS.md).

### Player of the Year

Each chat's `player_of_year` switch is **enabled by default**; an explicit off
choice is preserved. Managers can change it in the bot's notification settings
or Mini App and preview the current/previous year's candidates and rules.
Disabling stops new first-round votes; an ongoing election, including its runoff,
still finishes.

The previous calendar year's ranking uses the chat timezone and requires 50
settled predictions across 3 tournaments. Its percentile score combines points
(35%), correct-outcome rate (30%), exact-score rate (20%) and podiums per
participated tournament (15%). Both prediction rates use a 20-prediction prior at
the chat-wide average. Equal scores use points, exact predictions, then a stable
SHA-256 lottery keyed by chat/year/user; repeated previews cannot change the draw.

Finalists are frozen January 2–7, starting at 12:00 on January 2 in the chat's
local time. Fewer than three eligible players means no poll. Three finalists
enter an anonymous, single-choice native Telegram poll with hidden results and
shuffled options, silently pinned where the bot has permission. The poll runs
72 hours. A tie starts a 24-hour runoff; no votes or a second tie means no award.
The unique winner receives a permanent “Player of the Year · YYYY” badge for
that chat, visible in the bot and Mini App. The result and award commit atomically
with their outbox notification. The bot accepts the first verified closure and matches
each option by letter and name. The counts must add up to Telegram's voter total.
If the final update is missing two minutes after the deadline, the bot tries
to close the original poll. When Telegram already closed it, the bot can
verify its tally by briefly adding a button to that message. An empty or
incomplete edit response cannot settle the election. A Telegram admin
can reply to the original closed ballot with `/survey_result`. Repeating
the command cannot change the award.

In January the election view opens the previous year's vote when available.
The year selector still opens the current ranking. The Mini App uses the same
candidate letters as Telegram and hides the voting action at the deadline.

**Rollout:** after deploying this feature, run the existing **Register webhook**
workflow once. It adds `poll` to `allowed_updates` without dropping pending
updates. This is required for authoritative results from automatically closed
anonymous polls. No new environment variables are required.
