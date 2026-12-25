# Message cards and optional motion

Managers can choose the image for new polls in **Polls** and set other cards in
**Cards and animations** in Telegram and the Mini App. Notification presets leave
these choices alone. Existing posts stay as published.

| Setting | Default | Effect |
| --- | --- | --- |
| Message image cards (`visual_cards`) | On | Images for schedules, results, open standings, digests, milestones, annual ballot outcomes and finalist previews |
| Card animations (`widget_motion`) | Off | Highlights on logos, medals, standings and the statuette |
| Poll image (`chat_poll_media.mode`) | PHOTO | Match and annual election polls accept NONE, PHOTO or ANIMATION independently of result cards |
| Interactive cards (`widgets`) | Off | Private HTML widgets for standings, upcoming matches, results and annual candidates |

Migration 130 changes untouched NONE rows created by migration 84 to PHOTO.
Later changes, recorded opt-outs and ambiguous restores are preserved. Missing
settings use the same defaults in Telegram, the Mini App and the delivery code.
The poll preview starts with a still image even when animation is selected.
Choose **Play animation** to load the GIF. If playback fails, the preview
returns to the still image and explains why. The selected format stays in the
form until a manager changes it or saves it. Previewing never updates the group.
Telegram clients may display the animation as a file. Choose **Static card**
for an inline image across clients.

## Layout and delivery

Match posters keep the tournament above the teams, each transparent emblem above
its centered name, and the local date/time and series format below. A missing
or fully transparent emblem is replaced by initials on a shield. When animation
is enabled, only the shield edges catch the light. The letters stay still.
The timezone
comes from the chat and its UTC offset is printed. Final results replace VS with
the score and color the winning name green. Draws have no highlighted winner.
Results show the series format under the score. Forfeits have a separate label
and show a score only when it identifies a winner. Cancelled or postponed
matches and pending scores show their status without an obsolete start time.
Public card URLs revalidate the image on each request so corrections and
reschedules take effect as soon as the client reloads.
The accompanying message contains the standings.
The chat’s choice of plain text or tables controls the standings layout.
Match cards still show the teams and score when the rankings are collapsed.
Compact tournament reports use only visible standings for the image. When
every board is hidden, a new tournament report stays text-only.
When a correction arrives, the bot updates the automatic post for that
tournament, chat and topic. If all boards are now hidden, an existing native
attachment is replaced with a static tournament cover without names or scores.
Editing a caption alone would leave the original ranking visible. A failed
cover replacement therefore remains unconfirmed.

For other corrections, Telegram keeps the original photo or animation when
the group has since disabled cards. The bot places the updated caption above
the attachment and warns that the image is out of date. It does the same if
rendering fails or Telegram explicitly rejects all replacement formats.
Buttons and spoiler formatting stay with the corrected text. A timeout,
rate limit or loss of chat access never triggers a change of format.
A corrected text post can regain an image in a single rich edit.
The existing text standings, navigation buttons and reply/topic context are retained.
When a caption exceeds 1,000 characters, the bot keeps the image and the full
list together in one rich message. Links, Telegram timestamps, buttons and
topic context stay with it. If the rich message method is unavailable, the bot
tries the selected media with a short caption. Longer lists fall back to their
full HTML text when it fits in a standard Telegram message. If cards are
disabled and Telegram explicitly rejects rich messages, the same text fallback
keeps the original topic, reply, buttons and notification settings. A correction
edits the existing message. Private overlays never fall back to a public post.
An uncertain send is never retried in another format.

**Upcoming matches** previews the first six fixtures in the group time zone.
The text keeps the full list and voting buttons. Live matches have a status
label. A postponed match without a current voting deadline shows no stale
time on the card. Empty schedules stay text-only. The shared list created
by `/schedule` shows voting deadlines for the current topic.

The annual preview numbers up to three candidates by their preliminary rank.
An empty shortlist displays a text explanation. During voting, the image and
description use the same letters as the native poll options, even when Telegram
shuffles them. Each row has space for two lines of the name, points, outcome
accuracy and exact scores. The same layout supports a two-candidate runoff.
After a tie, the first column of figures shows the final vote counts.
The heading distinguishes a pending runoff, a tied second round and a ballot
with no votes. Vote counts stay off the card while voting is open.
The annual winner receives the gold player statuette on a dark pedestal.
The displayed year comes from the ballot. Names and year are
rendered dynamically. The asset in `internal/platform/matchcard/assets/player-year.png`
was generated with the built-in image generation tool from the selected design.
The asset contains no baked-in recipient, year or HLTV branding.

The renderers produce PNG and GIF locally. Text measurement and drawing share
the same DejaVu Sans and [Noto Sans CJK](../internal/platform/matchcard/assets/NOTICE.md)
font selection. Unsupported decorative symbols are omitted from images. Telegram
captions retain the original names.
The first points page, visible tournament results and scheduled digests include up
to three leaders. Shared places use separate rows. A hidden board stays out of
the image. Buttons and full standings stay in the message. An explicitly enabled
widget takes priority on a new private message. Card navigation edits the existing menu.

Text stays still throughout a three-second GIF. Thirty frames at 100 ms each
keep the duration stable during video conversion. The first frame shows current
positions, including ties. Highlights move over emblems, metal and row accents.
The file requests one playback. Telegram clients control the actual playback. Mini App shows
PNG first and only plays GIF after an explicit button press, including on devices
requesting reduced motion. Widgets respect `prefers-reduced-motion`, remember local
motion preferences and expose a replay button for result movement.

The renderer runs up to two encodes at a time. The five-minute in-memory cache is bounded
by sixteen entries and 24 MiB, and distinguishes content, logo revisions, year and
motion mode. Source logos are decoded only after byte and pixel-size checks.
The GIF encoder samples the plain, unlit background once and records the
coordinates of the highlights. Later frames visit only those coordinates.
Measure uncached encoding time and allocations for a match, standings and an
award with `go test -run '^$' -bench BenchmarkCardAnimation -benchmem ./internal/platform/matchcard`.
The public match-image endpoint contains public match information only. Private
rankings, candidate and award media are uploaded directly to Telegram or returned
through the authenticated, authorized Mini App menu.

If Telegram explicitly rejects an animation, the bot tries a static PNG before
falling back to text or a plain poll. Ambiguous responses and transport failures
do not trigger a second send in another format.

## Experimental widgets

The implementation follows the official `TelegramMessenger/widget-sandbox` format
and has been checked in its QuickJS sandbox. The production [sendWidget
method](https://core.telegram.org/bots/api#sendwidget) accepts private chats only.
Group messages use their configured image, animation or text without creating a
widget session. Private widgets use automatic dimensions and protected content.
Unsupported methods fall back to ordinary messages, with a short cooldown for
method-not-found errors. Webhook registration retries without widget
update types only on an explicit unsupported-update error from an older API.

HTML is embedded, network-free, size-bounded and immutable. Persisted snapshots
expire after thirty days; expired database rows are cleaned opportunistically on
subsequent widget creation. Queries recheck the feature switch, membership, original
chat, message and private recipient. Forwarded shared-widget requests receive no
private data. “My results” uses the authenticated actor and original chat scope and
never mutates the shared snapshot. Standings refresh retains the selected period
and minimum prediction sample. Larger rankings use the existing full menu.
