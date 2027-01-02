# Odds publication and ranking modes

Open **Settings → Administration → Predictions → Odds** in a private chat or
**Odds and rankings** in Mini App settings. Publication and ranking display have
separate selectors. Review the consequences before applying a choice. Ranking
visibility changes immediately. Informational sources have their own screen.
The scoring scale is under **Predictions → Scoring**. Enabling remains opt-in per chat; publication defaults to **2 (INFO)**.
Existing polls retain their original scoring rules. The enabled flag is frozen
per tournament; a publication policy is frozen separately for each new poll.

| Mode | Publication | Scoring |
| --- | --- | --- |
| 1 — WAIT | Wait for a complete correct-score quote; publish immediately when ready. At three hours before start, publish a standard poll if no quote is ready. | Odds are immutable at publication; incomplete markets contribute no odds stake. |
| 2 — INFO (default) | Publish the normal poll immediately; announce the first complete quote once in a separate message. | Informational only: ordinary points, no odds stake. |
| 3 — LATE | Publish immediately with the lock rule disclosed. Lock a shared quote one hour before start and announce it once. | The same fixed prices apply to every native poll prediction, including early votes. Without a quote from the lock window, use standard scoring. A poll created after the lock uses an available lock-window quote immediately or falls back to standard scoring. |
| 4 — SEPARATE | Publish the standard poll immediately; open a separate contest when the full quote is ready. | Independent selections, changeable until start, with fixed prices. Native poll votes remain unchanged. |
| INSTANT | Publish immediately using only a complete local model quote at send time. No external lookup or second poll. | The same vote earns ordinary points and a separate net result of K − 1 for the exact score or −1 for a miss. Without a full quote only ordinary points apply. |

SEPARATE keeps changes from migration 0155 onward. After a start-time correction,
the last selection received strictly before both the poll deadline and actual start
counts. A delayed Telegram retry keeps its original receipt time. Earlier choices
overwritten before migration cannot be reconstructed. Personal returns include
separate contests even without a native vote.

INSTANT requires a complete internal line observed by publication and a poll
published before the cutoff. Every scoring mode requires every valid series score and its price, including
the BO2 draw. A missing outcome removes the whole line from standings and
personal returns, even for players who picked another outcome. Ordinary points
and saved selections are preserved. SEPARATE lists only active contests with
a complete line, matching teams, format and schedule, before actual kickoff.
Periods without eligible stakes are omitted from the odds filters.

Selecting INSTANT in advanced settings does not change the points scale or ranking visibility.
The **Presets** menu in Telegram and Mini App previews changes before applying them.

| Preset | Points | Odds | Rankings |
| --- | --- | --- | --- |
| Points only | Keep current scale | Disabled | Standard |
| Points and analysis | Keep current scale | INFO | Standard |
| Dual rankings | SERIES | INSTANT | Both |
| Separate contest | Keep current scale | SEPARATE | Both |

Presets keep the market and preview opt-ins unchanged. Telegram and Mini App
apply the same domain rules within a chat settings transaction.

A failed send rolls back the quote. A successful retry freezes a fresh quote.
Keep migration 0150 in place while any settings or polls use INSTANT.

For INFO and SEPARATE, stop waiting one hour before start. Managers can enable **Odds unavailable at deadline** in poll notification settings.
The notice is off by default. An already published poll is
never replaced or rewritten. Companion notices link to the poll and are not
replies. During chat quiet hours they are sent silently, so a time-limited contest
can still open before the match. Their outbox event is created atomically with the policy transition;
`notice_message_id` prevents replay after a recorded successful send. Telegram
send and the database receipt remain non-atomic across a crash or ambiguous timeout.

Separate contests are available through **Menu → Odds contests** in Mini App,
the personal bot menu, and the group statistics menu. A native poll vote and
manager rights are not required; each listed chat is checked for membership. Membership and chat scope are checked on every action;
server-side vote writes recheck deadline, match status, teams, format and snapshot.
They use virtual units only: 1000 per prediction, exact-score payout of
1000 × decimal odds, net result = payouts minus stakes. No real-money transactions.

## Displaying prices alongside a poll

The chat manager can show the game-specific CS2 or Dota 2 model, the market, both or neither. Both
preview switches default to off and survive changes to notification presets.
The poll description labels the sources separately. In the Mini App, expand
**Match odds** on an unanswered poll or an active prediction to see frozen
prices. Unanswered rows follow the order of the published poll. After a vote
the screen uses the current fixture order for both teams and prices. Each
source can be turned off independently. When neither has prices the section
is hidden. Published options and scoring stay unchanged.

Market previews require an optional `ODDSPAPI_KEY`. An absent or empty key
disables external requests. `ODDSPAPI_BOOKMAKER` defaults to `unibet`.
If a matching complete quote is unavailable the poll goes out on time.
Enable **Send missing odds later** to allow one follow-up when a complete
quote appears before voting closes. Disabling either switch stops the
follow-up. The modes above still control scoring and contest notices.

The worker checks active subscriptions and games within the next 24 hours,
batches up to three tournaments and shares results across interested groups.
The local budget is seven data request reservations per UTC day, including two reserved
for the last hour, with a ceiling of 220 per calendar month. On cache misses the worker reserves capacity before checking the free account.
An unavailable account, ambiguous plan, automatic renewal or exhausted allowance
blocks the data request. Failed checks consume local reservations. Account
lookups are separate from metered data calls. See the [provider's quota rules](https://oddspapi.io/en/docs/requests-and-quota).
The provider receives sport and tournament filters. Polls, chat data and
player choices stay with the bot. Market prices are stored separately from
the scoring cache and never replace an internal quote.

## Ranking visibility

- BOTH (default): ordinary points and odds net returns remain separate tables.
- SINGLE + STANDARD: show only ordinary points.
- SINGLE + ODDS: show only odds net returns.

Visibility applies to chat statistics, match results, tournament results and
monthly/yearly ranking digests. It does not erase votes, merge scoring systems or
change achievement rules. INFO alone produces no odds ranking. A hidden ranking
can be shown again without losing its history.

## Quote generation

The background job generates internal quotes from completed CS2 and Dota 2
series. Quotes use the reciprocal of the model's exact-score probabilities,
rounded to two decimal places within the supported range. Each team needs
at least ten historical maps in its game. Unsupported series and insufficient
history follow the mode's normal fallback to standard scoring.

Quotes are shared across chats and anchored to team order, series format,
and scheduled start. The job looks for missing quotes in windows beginning
24, 6, 3, and 1 hour before kickoff. LATE requires a quote generated during
the final hour. Frozen polls retain the price and source already published.
The database records the model version, training cutoff, and quote time.

[Training and evaluation](OBSERVABILITY.md#evaluate-internal-odds)

## Personal return

Telegram's detailed odds standings and the Mini App's personal chat breakdown
show balance in virtual units. One settled prediction costs one unit (1000
internally). ROI is the net balance divided by the number of settled stakes,
expressed as a percentage. For example, a single correct pick at 1.64 yields
+0.64 and +64% ROI. A wrong pick yields −1.00 and −100% ROI. Missing prices,
cancellations and pending recounts contribute neither balance nor stakes.
The Mini App omits this field when there are no qualifying stakes.

## Shadow comparison

Run `go run ./cmd/compare-shadow 2026-12-01 2027-01-01` with a read-only
PostgreSQL connection configured through standard PG environment variables
or DATABASE_URL. The date range is UTC, with an exclusive upper bound.
The output contains aggregate losses grouped by game, model and cutoff.

Both windows use the internal score distribution frozen at the first qualifying
INSTANT publication. The publication window admits only lines available by
that time. T-15 updates the market input at 15 minutes before the scheduled
start, excluding late polls, rescheduled fixtures and early starts that would
leak results. Matching requires the same teams in the same order, confirmed
format and schedule. Each match contributes once per window across chats.

For each bookmaker, normalize reciprocal decimal prices and keep its latest
complete full-match quote, at most 30 minutes old. Conflicting quotes at the
same timestamp exclude the book. Average across distinct books. A BO2 market
requires a draw price. Winner probabilities only adjust the model's outcome
weights. They preserve the conditional distribution of scores within each
outcome. The resulting 25% and 50% blends are estimates.

Eligible counts valid baselines. Paired counts the common subset with an
eligible market. LogLoss uses exact scores and Brier uses match outcomes.
All three losses are null when Paired is zero. No model is promoted automatically.

For new OddsPapi previews and late notices, the maximum age is 30 minutes
from receipt. This is not a guarantee of the time of the last bookmaker
price change. Fixture discovery retains its separate two-hour cache.
Previously published internal prices remain frozen.

## Limited event pilots

For an operator-managed trial, set both `event_subscription.poll_match_ids`
and `poll_until` in the same transaction as the temporary subscription.
The list restricts automatic polls, including retries, overlapping team follows
for that event and quote collection. The deadline blocks further publications.
It does not close an existing poll or restore chat settings. Restore the original
subscription and settings separately. Ordinary subscriptions have both fields
unset. Explicitly subscribing again clears the limit.

## Points scale overrides in Telegram

In private group administration, open the points scale and select an enabled
game, or open a subscribed tournament to set its scale. A tournament selection
takes precedence over its game, then the group default. Choose inheritance to
remove a selection. An explicit selection stays fixed even when it currently
matches the parent. Changing the group preset preserves these selections.

The bot refreshes unsent drafts before publication. Published polls and pending
delivery confirmations retain their original scale. Overrides affect points
only. Odds publication and ranking visibility remain group settings.

In Mini App, select a managed group and open **Predictions → Game and tournament
scoring**. Each inherited value shows the effective parent scale. Only enabled
games and active subscriptions for upcoming or running tournaments are editable.
A change saves one selection at a time and leaves other groups untouched.

## AI forecast history

Recent results and previous AI assessments exclude the target match and
other disciplines. A completed series must have a valid final score and
a recorded result before the forecast cutoff. Results with a later update
are omitted from that historical sample, even if the match started earlier.
The tournament record uses the same forecast time limit. This selection
reads local data and does not change published forecasts or settlement.

## Personal comparisons with AI

The forecast and its registration in each chat must both precede poll
closure and actual kickoff. Until kickoff is known, comparisons use the
current scheduled start. If both start times are missing, the AI comparison
stays unavailable. Schedule corrections never rewrite the saved forecast.

Personal results compare a player's points with AI on shared polls. The AI
total includes eligible polls the player skipped within each qualifying chat.
The query groups by chat before merging results. A match published in two
groups can therefore contribute twice, each time under its own poll rules.

All-time and tournament comparisons use one SQL statement. Day, month and
year comparisons first read group time zones, then pass local calendar bounds
to one grouped query. The database test checks the number of statements,
including batched queries, and compares individual groups across the date
line. These reads use saved forecasts and never request a new AI prediction.
