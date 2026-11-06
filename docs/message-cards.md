# Message cards and optional motion

All presentation switches below default to **off**. Managers can change them in
both the bot's notification settings and Mini App → Settings → Cards and animations.
Notification presets deliberately leave these switches alone.

| Switch | Effect |
| --- | --- |
| Message image cards (`visual_cards`) | Native Telegram photo/GIF for match results and the annual winner; illustrated annual preview in Mini App and the bot menu |
| Card animations (`widget_motion`) | Logo/statuette highlights, ranking movement in widgets, optional animated poll media; requires the corresponding card or poll-media switch |
| Match card in polls (`poll_media`) | Media inside new match and annual-election polls |
| Interactive cards (`widgets`) | Experimental HTML cards for standings, upcoming matches, results and annual candidates |

## Layout and delivery

Match posters keep the tournament above the teams, each transparent emblem above
its centered name, and the local date/time and series format below. The timezone
comes from the chat and its UTC offset is printed. Final results replace VS with
the score and color the winning name green. Draws have no highlighted winner.
**The result image contains no leaderboard and is never combined with one.**
The existing text standings, navigation buttons and reply/topic context are retained.
Captions that would exceed Telegram's limit keep the complete ordinary message
instead of silently truncating participants.

Annual polls show three equally treated finalists, with points, accuracy and exact
scores in the same order for everyone. Voting remains a native poll. The annual
winner receives the selected classical gold player statuette on a dark pedestal.
The year is the ballot's award year, not the publication date. Names and year are
rendered dynamically. The asset in `internal/platform/matchcard/assets/player-year.png`
was generated with the built-in image generation tool from the selected design;
it contains no baked-in recipient, year or HLTV branding.

The renderers produce PNG and GIF without external services, browsers or FFmpeg.
Highlights affect emblem pixels or gold surfaces only. Text and the backdrop stay
still. GIFs contain about 1.4 seconds of motion and a final hold, and request no
looping; Telegram clients can choose their own playback behavior. Mini App shows
PNG first and only plays GIF after an explicit button press, including on devices
requesting reduced motion. Widgets respect `prefers-reduced-motion`, remember local
motion preferences and expose a replay button for result movement.

A shared render gate serializes encodes. The five-minute in-memory cache is bounded
by sixteen entries and 24 MiB, and distinguishes content, logo revisions, year and
motion mode. Source logos are decoded only after byte and pixel-size checks.
The public match-image endpoint contains public match information only; private
rankings, candidate and award media are uploaded directly to Telegram or returned
through the authenticated, authorized Mini App menu.

Explicit media rejection falls back to an ordinary message/poll. Transport errors
and ambiguous responses are never retried as another format: the first send could
already have succeeded. Known topic/reply/migration handling is preserved.

## Experimental widgets

The implementation follows the official `TelegramMessenger/widget-sandbox` format
and has been checked in its QuickJS sandbox. Availability on the production Bot API
is not assumed. Unsupported methods fall back to ordinary messages, with a short
cooldown for method-not-found errors. Webhook registration retries without widget
update types only on an explicit unsupported-update error from an older API.

HTML is embedded, network-free, size-bounded and immutable. Persisted snapshots
expire after thirty days; expired database rows are cleaned opportunistically on
subsequent widget creation. Queries recheck the feature switch, membership, original
chat, message and private recipient. Forwarded shared-widget requests receive no
private data. “My results” uses the authenticated actor and original chat scope and
never mutates the shared snapshot. Standings refresh retains the selected period
and minimum prediction sample. Larger rankings use the existing full menu.
