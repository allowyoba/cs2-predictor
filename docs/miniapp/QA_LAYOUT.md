# Mini App layout and behavior checks

## Status of the image references

Historical Figma PNG renders were removed from the repository because they no longer
represented current settings, RU/EN copy or Stars support. Store new screenshot
results as QA artifacts outside the source tree. This documentation refresh does
not claim a fresh visual run on real Telegram clients.

## Required checks before a UI release

| Area | Cases |
|---|---|
| Width | 320, 360, 390, 412, 430 px and 768 px with lateral safe areas |
| Languages | RU and EN, switching with a screen already open |
| Text | Long team/event/user names, font scaling, Cyrillic provider names in EN |
| Data | Loading, empty history, empty filtered result, large numbers |
| Access | Outside Telegram, invalid/expired launch, pending/refused/granted access |
| Stale links | An unknown screen opens Home with a localized notice after access verification |
| Chat selection | On a missing chat list, retry the same filter. On an empty list or a chat-only refusal, switch to all chats only after explicit selection. Keep the current screen and game. |
| Network | Timeout, retry, API error, reconnect |
| Settings | Successful save, rejected save and rollback, revoked manager rights |
| Group settings | Full series points scale, aligned quiet hours, touch targets of at least 44 px for pickers |
| Poll preview | Default image, opt-in animation, disabled media and missing image. Keep the card and playback control inside the preview. |
| Support | Invalid amount, quota, cancel/fail/paid window states, delayed receipt |
| Navigation | BackButton, keyboard focus, safe areas, last row above bottom navigation |

Normal content must not overflow horizontally. Cards grow with text; text grid/flex
children use `minmax(0,1fr)` / `min-width:0`. Logo failures show initials. Result
states combine text/symbol/color. Wide data tables may scroll inside their labelled region.
Check `prefers-reduced-motion` and labels on icon-only controls.

## Critical journeys

1. Open Matches in a group with two unanswered polls. Follow the first link, record a pick
   in a test chat, return and check that the pick moved to the saved list. Verify the link
   after a deadline, a reschedule and a lost membership. Never send test polls to a live group.
2. Open Results, choose a period, open Full history, filter a result, load another page
   and expand a score. Confirm the rules belong to the published poll. Check mixed rules.
3. Switch between form, games and teams in Insights. Open a day and inspect its predictions.
   Use the text alternative of each graph. Check the chart without enough data.
4. Check medals, goals and Player of the Year. Election counts are hidden until verified.
   Switch groups and confirm that the previous group’s poll and ballot do not reappear.
5. Edit a personal field. Use the device time zone. Leave and return. Confirm that changing
   language or theme does not submit unrelated fields or open an administrative view.
6. As a manager, open Chat settings, choose a group and edit media and odds. Saving one
   draft must preserve the other. Revoke rights and check that the form is cleared.
7. Only a Telegram group admin should see Setup polls. Select questions in two sections,
   review the target and answers, go back, then submit once against a test backend.
   The receipt and Back must never replay a send. Repeat after losing admin rights.
8. Test the group and private bot separately. The shared schedule belongs to one topic.
   User-specific views open in private. Old buttons recheck access and keep the original group.

## Automated checks and their limits

```bash
node --check internal/miniapp/static/app.js
node --check internal/miniapp/static/i18n.js
node --check internal/miniapp/static/translations.js
node scripts/miniapp-browser-smoke.mjs
MINIAPP_BROWSER=webkit node scripts/miniapp-browser-smoke.mjs
make vet
make check
make test-integration
```

The browser check uses Playwright with synthetic responses. Set `MINIAPP_CHROMIUM`
to a local Chromium executable when the bundled browser is unavailable.
For WebKit install the matching Playwright browser or set `MINIAPP_WEBKIT`.
The flow checks RU/EN, bottom insets at 200% root text, grouped surveys,
keyboard return, rejected writes and stale responses. The code uses local fixtures.
The settings flow checks five widths, an unreadable animation with a static
fallback, an unreadable still image, and saving with images turned off.

`internal/miniapp/i18n_test.go` checks catalogue parity, placeholders, referenced
keys and translation markers. Its runtime check uses Node when available; absence
of Node skips that runtime portion. Syntax/catalogue checks do not prove layout,
contrast or Telegram WebView compatibility. Record the commit, client, viewport,
language and result when running visual acceptance.
