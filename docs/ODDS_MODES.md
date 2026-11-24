# Odds publication and ranking modes

Managers configure **Odds and rankings** in Mini App settings or the bot's odds
settings. Enabling remains opt-in per chat; publication defaults to **2 (INFO)**.
Existing polls retain their original scoring rules. The enabled flag is frozen
per tournament; a publication policy is frozen separately for each new poll.

| Mode | Publication | Scoring |
| --- | --- | --- |
| 1 — WAIT | Wait for a complete correct-score market; publish immediately when ready. At three hours before start, publish a standard poll if no market is ready. | Odds are immutable at publication; incomplete markets contribute no odds stake. |
| 2 — INFO (default) | Publish the normal poll immediately; announce the first complete quote once in a separate message. | Informational only: ordinary points, no odds stake. |
| 3 — LATE | Publish immediately with the lock rule disclosed. Lock a shared quote one hour before start and announce it once. | The same fixed prices apply to every native poll prediction, including early votes. Without a quote from the lock window, use standard scoring. A poll created after the lock uses an available lock-window quote immediately or falls back to standard scoring. |
| 4 — SEPARATE | Publish the standard poll immediately; open a separate contest when the full market is ready. | Independent selections, changeable until start, with fixed prices. Native poll votes remain unchanged. |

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

## Ranking visibility

- BOTH (default): ordinary points and odds net returns remain separate tables.
- SINGLE + STANDARD: show only ordinary points.
- SINGLE + ODDS: show only odds net returns.

Visibility applies to chat statistics, match results, tournament results and
monthly/yearly ranking digests. It does not erase votes, merge scoring systems or
change achievement rules. INFO alone produces no odds ranking. A hidden ranking
can be shown again without losing its history.

## API request economy

Only the cluster-locked background job calls OddsPapi. Settings, rankings, opening
contests and choosing a prediction use the database and never call the odds API.

- Match searches are shared across chats and replicas, anchored to teams, format
  and scheduled start. A changed anchor invalidates reuse.
- Missing markets are searched in windows starting 24, 6, 3 and 1 hours before
  start, at most once per window after a completed lookup, persisted across restarts.
- INFO, WAIT and SEPARATE use the first complete quote for publication.
  The collector can refresh a published market once near kickoff for evaluation.
  Final-hour lookups use only quotes observed during that hour.
- Shared HTTP caches last one hour. Odds requests batch up to three tournaments;
  all matches using the same batch reuse the response. Per-tournament cache entries
  also prevent refetches when the set or order of requested tournaments changes.
- Persistent application limits remain 7 requests/day and 220/month (UTC),
  including failures. These are application limits, not a claim about a plan.
- Authentication/access failures pause requests for 24 hours; throttling for one
  hour; transport and other HTTP failures for 15 minutes. The pause is shared in
  Postgres and checked before reserving another request. Cached valid data remains
  readable. Deferred searches can retry after the pause without spending requests
  on every dispatch. An exhausted daily allowance is remembered until the next
  UTC day, with the final-hour reserve checked separately. Quota and cooldown
  diagnostics record the first occurrence per match, window and 15-minute bucket.

These windows are polling policy, not a bookmaker publication guarantee. A missing
fixture, incomplete/suspended market, quota exhaustion or unsafe match mapping
cannot be replaced with invented prices or another bookmaker's market.

Contracts: [OddsPapi fixtures](https://oddspapi.io/en/docs/get-fixtures),
[batch odds](https://oddspapi.io/en/docs/get-odds-by-tournaments),
[quota](https://oddspapi.io/en/docs/requests-and-quota).
