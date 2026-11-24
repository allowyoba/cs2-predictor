# Odds publication and ranking modes

Managers configure **Odds and rankings** in Mini App settings or the bot's odds
settings. Enabling remains opt-in per chat; publication defaults to **2 (INFO)**.
Existing polls retain their original scoring rules. The enabled flag is frozen
per tournament; a publication policy is frozen separately for each new poll.

| Mode | Publication | Scoring |
| --- | --- | --- |
| 1 — WAIT | Wait for a complete correct-score quote; publish immediately when ready. At three hours before start, publish a standard poll if no quote is ready. | Odds are immutable at publication; incomplete markets contribute no odds stake. |
| 2 — INFO (default) | Publish the normal poll immediately; announce the first complete quote once in a separate message. | Informational only: ordinary points, no odds stake. |
| 3 — LATE | Publish immediately with the lock rule disclosed. Lock a shared quote one hour before start and announce it once. | The same fixed prices apply to every native poll prediction, including early votes. Without a quote from the lock window, use standard scoring. A poll created after the lock uses an available lock-window quote immediately or falls back to standard scoring. |
| 4 — SEPARATE | Publish the standard poll immediately; open a separate contest when the full quote is ready. | Independent selections, changeable until start, with fixed prices. Native poll votes remain unchanged. |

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
