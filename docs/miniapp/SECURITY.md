# Mini App security

Static `/app/` files are public; personal API reads and writes are authenticated
and access-gated. Opening the HTML page is not evidence of access to predictions.

## Authentication

[VerifyInitData](../../internal/app/httpapi/initdata.go) checks HMAC-SHA256 using
Telegram's [documented validation scheme](https://core.telegram.org/bots/webapps#validating-data-received-via-the-mini-app)
and compares the signature in constant time. Only the signed user ID is trusted;
query/body `user_id` values do not select the authenticated person.

The current `auth_date` window is **24 hours in either direction**, including future
clock skew. This describes the implementation, not a Telegram-mandated lifetime.
Rejected launches return `401`; raw initData is not logged. The client sends it in
`Authorization: tma …`. The server's legacy `init_data` query fallback should not be
used in new clients because URLs can enter history and intermediary logs.

A saved personal language overrides the signed user's `language_code`; UI use of
`initDataUnsafe` is only a first-render convenience, never server authorization.

## Authorization

- With approval enabled, ordinary users request a Mini App grant from the bot or app.
- Root operators from `DEPLOY_NOTIFY_CHAT_IDS` grant access and are exempt from the grant check.
- When approval is required, authenticated users without a grant get `403` and their access state.
  An empty `status` means no request exists yet. The app offers a request button and waits for a tap.
  A group-specific refusal without this field keeps the personal dashboard available.
- `GET` and `POST /me/access` allow a verified launch without a grant; other personal routes require one.
- Operator status does not authorize reading another user's personal stats.
- The management index contains historical grants. Before returning a group's name or settings,
  the server checks the current Telegram role and any applicable moderator permission.
  A settings list requires `manage_group_settings`. Full and summary reads use the same policy.
  Each request checks a group once per list, with up to four concurrent checks.
  When the personal menu also shows today's matches, a live role lookup can confirm
  membership for that same user and group within this render. The next action checks
  again. This shortcut never authorizes a settings change.
- Group settings reads and writes require an active group with a negative ID. The server
  checks permissions again on each request. Legacy personal writes verify the allowed list
  before starting the database transaction. Personal-only reads and writes skip groups.
- The private menu filters buttons by capability. Tournament actions require `manage_events`.
  Group follows of teams and players require `manage_matches`. The default topic and game
  selection require `manage_group_settings`. Administrative statistics require `view_stats`.
  A role observed while rendering the current screen never authorizes a write.
- `can_start_setup` reflects the live Telegram administrator decision for that settings
  request. A moderator grant alone cannot launch the initial survey. The menu handler
  and delivery worker recheck the administrator, target group, topic and question set.
  A queue receipt does not prove delivery or apply the winning choice.
- Embedded menu navigation accepts `back_callback` only when it matches the current
  return button. The initial return path can close the embedded flow. The UI never
  synthesizes a back action by resending the previous request body.
- Disabling a game and unsubscribing from a tournament share a 24-hour approval flow.
  The server checks both parties in the original group before delivering a request and
  when acting on it. If the requester is the only reachable manager with the required
  permission, they may confirm again. The decision and group change commit together.
  A direct game-disable patch returns `409` and leaves all fields intact.
- Leaving a screen invalidates late menu and settings responses. A group denial removes
  that group's controls and draft. A retry reloads data without replaying a write.

- Active predictions and annual elections recheck membership before returning group data.
  Private history survives departure. Annual awards omit poll links when access cannot be verified.
  Election counts remain hidden until closure is confirmed.
- The client may share a pending signed GET only within the same launch, screen and complete query.
  It clears the request on completion and rechecks the launch and cancellation after decoding.
  A global denial removes personal content. A single group's denial affects only its controls.

## Data and rendering

Personal JSON uses `Cache-Control: no-store`. Public team catalogues and cached
logos are cacheable because they contain no personal prediction history. The page
renders provider/user strings as text rather than inserting them into `innerHTML`.

Assets are embedded in the bot binary; there is no separate production static
checkout. HTTP headers include `nosniff` and a referrer policy. Caddy exposes only
`/telegram/webhook`, `/healthz/ready`, `/version`, `/app`, `/app/*`, `/api/miniapp/*`;
`/metrics` and `/healthz/live` are not public in the production proxy configuration.

## Stars payments

Invoice creation requires both a valid launch and a Mini App grant. The server
validates the integer amount, binds the invoice to the signed user and allows at
most five new invoices per user per minute. Checkout also checks `XTR`, amount,
owner, age and reservation for a single checkout query. Only `successful_payment`
persists the payment receipt; frontend `openInvoice` status is presentation only.
See [payment flow](README.md#добровольная-поддержка).

Paid receipts survive the unpaid-invoice retention sweep. No bot token or provider
secret reaches the browser. The bot handles `/paysupport`; automatic refund UI is
not implemented.

## Current boundaries

There is no ambient cookie/session credential, so the app does not use cookie-based
CSRF machinery. There is no general Mini App request limiter; the Stars invoice
quota is a narrower exception, and the webhook has its own independent limiter.
There is no claim here of a completed penetration test, CSP audit or measured
accessibility certification. Relevant checks live in `miniapp_auth_test.go`,
`miniapp_settings_test.go`, `miniapp_donation_test.go` and Telegram payment tests.
