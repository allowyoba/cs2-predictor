# Mini App layout and behavior checks

## Status of the image references

Historical Figma PNG renders were removed from the repository because they no longer
represented current settings, RU/EN copy or Stars support. Store new screenshot
results as QA artifacts outside the source tree. This documentation refresh does
not claim a fresh visual run on real Telegram clients.

## Required checks before a UI release

| Area | Cases |
|---|---|
| Width | 320, 360, 390, 412, 430 px and narrow Desktop |
| Languages | RU and EN, switching with a screen already open |
| Text | Long team/event/user names, font scaling, Cyrillic provider names in EN |
| Data | Loading, empty history, empty filtered result, large numbers |
| Access | Outside Telegram, invalid/expired launch, pending/refused/granted access |
| Network | Timeout, retry, API error, reconnect |
| Settings | Successful save, rejected save and rollback, revoked manager rights |
| Group settings | Full series points scale, aligned quiet hours, touch targets of at least 44 px for pickers |
| Poll preview | Default image, opt-in animation, disabled media and missing image. Keep the card and playback control inside the preview. |
| Support | Invalid amount, quota, cancel/fail/paid window states, delayed receipt |
| Navigation | BackButton, keyboard focus, safe areas, last row above bottom navigation |

Normal content must not overflow horizontally. Cards grow with text; text grid/flex
children use `minmax(0,1fr)` / `min-width:0`. Logo failures show initials. Result
states combine text/symbol/color. Intentional horizontal rails may scroll.
Check `prefers-reduced-motion` and labels on icon-only controls.

## Automated checks and their limits

```bash
node --check internal/miniapp/static/app.js
node --check internal/miniapp/static/i18n.js
node --check internal/miniapp/static/translations.js
node scripts/miniapp-browser-smoke.mjs
make check
make test-integration
```

The browser check uses Playwright with synthetic responses. Set `MINIAPP_CHROMIUM`
to a local Chromium executable when the bundled browser is unavailable.
The settings flow checks five widths, an unreadable animation with a static
fallback, an unreadable still image, and saving with images turned off.

`internal/miniapp/i18n_test.go` checks catalogue parity, placeholders, referenced
keys and translation markers. Its runtime check uses Node when available; absence
of Node skips that runtime portion. Syntax/catalogue checks do not prove layout,
contrast or Telegram WebView compatibility. Record the commit, client, viewport,
language and result when running visual acceptance.
