# Team logos and the local image cache

The Mini App gets catalogue data and image bytes from the bot. A user's browser
loads team/game logos from the same origin rather than the providers' CDNs.

## Sources and display preference

| Source | Coverage in this project | Stored metadata |
|---|---|---|
| PandaScore | Teams observed in CS2 and Dota 2 match synchronization | Provider logo URL and location |
| HLTV through Apify | CS2 teams returned by the configured ranking job | HLTV logo URL and location |
| Game artwork | Supported game logos mirrored by the application | Cached game image |

The number of ranked teams depends on the downloaded payload and `APIFY_MAX_TEAMS`;
it is not fixed to thirty. HLTV enrichment is optional. Source URLs remain separate
in `team.logo_url` and `team.hltv_logo_url`; preferring one does not overwrite the other.

For a catalogue request, `logos=provider` is the default and `logos=hltv` prefers
HLTV for CS2. The UI also accepts `?logos=hltv`. Country flags use the managed chat's
separate preference. Do not assume a flag setting also changes the Mini App's logo source.

Fallback order:

1. A cached logo from the preferred source.
2. A cached logo from the other source.
3. Initials rendered by the client, also used if an image fails to load.

The logo explanation is under **Menu → Help**. Match rows, including history, render
the same team mark with initials while waiting. Both the bot and Mini App use
the first letter or digit from each of the first two words. A single word supplies up
to two characters. Decorative symbols are skipped. A source change drops obsolete responses.
The image and the fallback are decorative when the adjacent team name is present.

## Mirroring

[LogoMirror](../../internal/app/logo_mirror.go) downloads catalogue URLs on the
server with pacing, validates size/type and stores bytes, a digest and display-chip
metadata in PostgreSQL. The download limit is **512 KiB** per image. Cache population
runs in the background; a provider URL alone does not mean bytes are available yet.

The catalogue selects a light/dark backing plate from measured logo metadata so
light wordmarks remain visible. Game accents do not replace semantic result colors.

## Public API

- `GET /api/miniapp/v1/teams?game=cs2&logos=hltv` — catalogue and local image URLs.
- `GET /api/miniapp/v1/teams/{uuid}/logo?src=provider|hltv` — cached team bytes.
- `GET /api/miniapp/v1/games/{code}/logo` — cached game bytes.

These routes expose no prediction data and require no Telegram launch signature.
Returned image URLs include `v=<digest>`; image responses have ETag and immutable
cache headers. Missing cached bytes return `404`; unavailable cache dependencies
return `503`. See [API.md](API.md).

## Extending sources

Keep source identity, metadata and cache entries separate. Reuse the enrichment and
mirror ports for analogous providers instead of adding an independent image-fetch
path to the frontend. Valorant and LoL design tokens do not imply an active catalogue.
