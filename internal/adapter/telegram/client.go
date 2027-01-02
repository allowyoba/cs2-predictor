package telegram

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/platform/common"
)

// Config holds the Telegram Bot API client settings.
type Config struct {
	SharedPacing  SharedPacing
	BaseURL       string
	Token         string
	WebhookSecret string

	// GlobalMessagesPerSecond/PerChatMessagesPerSecond pace outbound calls
	// below Telegram's own ceilings. Zero (the zero value, and what tests
	// use) disables pacing entirely; production passes real limits — see
	// DefaultGlobalMessagesPerSecond.
	GlobalMessagesPerSecond  float64
	PerChatMessagesPerSecond float64
}

func DefaultConfig() Config {
	return Config{BaseURL: "https://api.telegram.org"}
}

// APIError wraps a Telegram Bot API failure. It intentionally never embeds
// the underlying transport error (which could contain the request URL, and
// therefore the bot token). Descriptions are for classification, never logs.
type APIError struct {
	Method  string
	Message string

	// ErrorCode/RetryAfter are populated for a 429 "Too Many Requests"
	// response (RetryAfter in seconds, from Telegram's own
	// parameters.retry_after). Call already retries on this
	// automatically; these fields are exposed mainly for tests and
	// logging.
	ErrorCode     int
	RetryAfter    int
	transientRead bool
	// MigrateToChatID is the supergroup id that replaced the chat this
	// call was aimed at (Telegram's own parameters.migrate_to_chat_id).
	// Set only for that error, and the only way a caller can learn the new
	// id without having seen the group's migration service message.
	MigrateToChatID int64
}

func (e *APIError) Error() string { return e.Message }

func (e *APIError) TelegramStatus() int {
	if e == nil {
		return 0
	}
	return e.ErrorCode
}

func (e *APIError) isDescriptionContains(substrings ...string) bool {
	lower := strings.ToLower(e.Message)
	for _, s := range substrings {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

// IsTopicUnavailable matches Telegram's error text for a removed/invalid
// forum topic (e.g. "message thread not found").
func (e *APIError) IsTopicUnavailable() bool { return e.isDescriptionContains("thread", "topic") }

// MigratedTo returns the supergroup id that replaced the target chat, and
// whether this error is that migration at all. A group upgraded to a
// supergroup gets a brand-new id, and every message still addressed to the
// old one fails until it is re-aimed.
func (e *APIError) MigratedTo() (int64, bool) {
	return e.MigrateToChatID, e.MigrateToChatID != 0
}

// IsReplyUnavailable matches Telegram's error text for a reply target that
// no longer exists (e.g. "message to be replied not found").
func (e *APIError) IsReplyUnavailable() bool {
	return e.isDescriptionContains("replied", "reply message")
}

// IsRateLimited is true for Telegram's 429 "Too Many Requests".
func (e *APIError) IsRateLimited() bool { return e.ErrorCode == http.StatusTooManyRequests }

// IsUnreachableUser matches Telegram's refusals to deliver a private
// message: a user who never started a chat with the bot, one who blocked
// it, or a deactivated account. All three mean "don't retry, and stop
// counting on this person" rather than "something went wrong".
func (e *APIError) IsUnreachableUser() bool {
	return e.ErrorCode == http.StatusForbidden ||
		e.isDescriptionContains("bot can't initiate conversation") ||
		e.isDescriptionContains("bot was blocked") ||
		e.isDescriptionContains("user is deactivated") ||
		e.isDescriptionContains("chat not found")
}

// IsBotRemovedFromChat matches getChatMember's refusal once the bot itself
// is no longer in the chat: a stale "manage chats" entry from before it was
// kicked, or a group deleted outright. Distinct from IsUnreachableUser,
// which is about a private-chat user, not a group the bot used to be in.
func (e *APIError) IsBotRemovedFromChat() bool {
	return e.ErrorCode == http.StatusForbidden ||
		e.isDescriptionContains("bot is not a member", "chat not found", "member list is inaccessible")
}

// IsNotModified matches editMessageText's error for editing a message with
// content identical to what it already has (e.g. a double-tap on the same
// menu button) — not a real failure, safe to treat as a no-op success.
func (e *APIError) IsNotModified() bool { return e.isDescriptionContains("message is not modified") }

// IsEditUnavailable matches targets Telegram reports as missing or uneditable.
func (e *APIError) IsEditUnavailable() bool {
	return e.isDescriptionContains("message to edit not found", "message can't be edited", "message is too old")
}

// IsPollAlreadyClosed matches stopPoll's error for a poll Telegram already
// auto-closed via sendPoll's close_date — expected, not a real failure,
// once a poll carries its own close_date (see PollGateway.Send): the
// scheduled close job's own stopPoll call can lose the race to Telegram's
// own timer and arrive after it already closed the poll. Telegram uses (at
// least) two different wordings for this — "poll has already been closed"
// and "poll can't be stopped" — confirmed in production: a poll matching
// only the first wording left CloseDue retrying the same stuck poll every
// tick indefinitely, since it never counted as success and so never
// persisted the local CLOSED status.
func (e *APIError) IsPollAlreadyClosed() bool {
	return e.isDescriptionContains("poll has already been closed", "poll can't be stopped")
}

// Client is the single generic Bot API caller — every Bot API method goes
// through Call(method, payload) rather than a per-method typed wrapper.
type Client struct {
	config     Config
	httpClient *http.Client
	sleep      func(ctx context.Context, d time.Duration) error // overridable in tests
	limiter    *rateLimiter
}

func NewClient(config Config, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{config: config, httpClient: httpClient, sleep: sleepContext,
		limiter: newRateLimiter(config.GlobalMessagesPerSecond, config.PerChatMessagesPerSecond)}
}

// GetMe resolves the bot's own identity — used once at startup to learn its
// @username for t.me/<username>?start=... deep links (nothing else in this
// adapter needs it, so it isn't cached here; the caller is expected to
// resolve it once and hold onto the result).
func (c *Client) GetMe(ctx context.Context) (User, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	raw, err := c.Call(ctx, "getMe", nil)
	if err != nil {
		return User{}, err
	}
	var me User
	if err := json.Unmarshal(raw, &me); err != nil {
		return User{}, err
	}
	return me, nil
}

// WebhookInfo implements app.WebhookInspector: Telegram's own account of
// whether it can deliver updates to this bot. Nothing on the receiving
// side can answer that — a webhook Telegram can't reach produces no
// requests at all, which is indistinguishable from a quiet afternoon.
func (c *Client) WebhookInfo(ctx context.Context) (common.WebhookInfo, error) {
	raw, err := c.Call(ctx, "getWebhookInfo", nil)
	if err != nil {
		return common.WebhookInfo{}, err
	}
	var info struct {
		URL                string   `json:"url"`
		PendingUpdateCount int      `json:"pending_update_count"`
		AllowedUpdates     []string `json:"allowed_updates"`
		LastErrorDate      int64    `json:"last_error_date"`
		LastErrorMessage   string   `json:"last_error_message"`
		IPAddress          string   `json:"ip_address"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return common.WebhookInfo{}, err
	}
	out := common.WebhookInfo{
		URL: info.URL, PendingUpdateCount: info.PendingUpdateCount, AllowedUpdates: info.AllowedUpdates,
		LastErrorMessage: info.LastErrorMessage, IPAddress: info.IPAddress,
	}
	if info.LastErrorDate > 0 {
		out.LastErrorAt = time.Unix(info.LastErrorDate, 0).UTC()
	}
	return out, nil
}

// BotCommand is one entry Telegram shows in a chat's "/" command menu.
// Command is the bare name (no leading slash, lowercase letters/digits/
// underscores, ≤32 chars); Description is the one-line explanation shown
// next to it (≤256 chars).
type BotCommand struct {
	Command     string `json:"command"`
	IsEphemeral bool   `json:"is_ephemeral,omitempty"`
	Description string `json:"description"`
}

// botCommandScope selects which chats a SetMyCommands call applies to.
// Telegram resolves the most specific scope that matches a given chat, so
// "all_private_chats"/"all_group_chats" only need setting once each — no
// per-chat calls.
type botCommandScope struct {
	Type string `json:"type"`
}

var (
	scopeAllPrivateChats       = botCommandScope{Type: "all_private_chats"}
	scopeAllGroupChats         = botCommandScope{Type: "all_group_chats"}
	scopeAllChatAdministrators = botCommandScope{Type: "all_chat_administrators"}
)

func commandPayload(commands []BotCommand, scope botCommandScope, languageCode string) map[string]any {
	payload := map[string]any{"commands": commands, "scope": scope}
	if languageCode != "" {
		payload["language_code"] = languageCode
	}
	return payload
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Longer cooldowns end interactive attempts without shortening Retry-After.
const (
	maxRetryAttempts = 3
	maxRetryWait     = 30 * time.Second
)

type apiEnvelope struct {
	OK          bool            `json:"ok"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
	Parameters  *struct {
		RetryAfter int `json:"retry_after"`
		// MigrateToChatID arrives when the target group has since been
		// upgraded to a supergroup: the old id is dead, and this is the
		// one Telegram wants instead.
		MigrateToChatID int64 `json:"migrate_to_chat_id"`
	} `json:"parameters"`
}

// Call POSTs payload as JSON to {baseUrl}/bot{token}/{method} and returns
// the raw "result" field. Queued calls defer on 429. Interactive calls retry, honoring
// Telegram's own retry_after (within maxRetryWait, up to maxRetryAttempts
// times) — safe to retry because a 429 means Telegram rejected the request
// before processing it. Only the read-only startup identity check may retry
// an ambiguous transport failure.
func (c *Client) Call(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	payload = silentPayload(ctx, method, payload)
	raw, err := c.callPresented(ctx, method, payload)
	if err != nil && canUseTextOnly(ctx, method, payload, err) {
		plain := context.WithValue(withoutMediaPresentation(ctx), richKey{}, nil)
		return c.callPresented(plain, method, payload)
	}
	return raw, err
}

func (c *Client) callPresented(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	if raw, handled, err := prepareMediaPresentation(ctx, method, payload); handled || err != nil {
		return raw, err
	}
	method, payload = prepareRich(ctx, method, payload)
	method, payload, raw, handled, err := presentCall(ctx, method, payload)
	if handled || err != nil {
		return raw, err
	}
	if common.IsQueuedDelivery(ctx) {
		return c.callQueued(ctx, method, payload)
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetryAttempts; attempt++ {
		result, err := c.doCall(ctx, method, payload)
		if err == nil {
			return result, nil
		}
		lastErr = err

		apiErr, ok := err.(*APIError)
		if !ok || attempt == maxRetryAttempts {
			return nil, err
		}
		wait := apiErr.retryDelay(method, attempt)
		if wait <= 0 {
			return nil, err
		}
		if sleepErr := c.sleep(ctx, wait); sleepErr != nil {
			return nil, &notSentError{sleepErr}
		}
	}
	return nil, lastErr
}

func (e *APIError) retryDelay(method string, attempt int) time.Duration {
	if e.IsRateLimited() {
		if e.RetryAfter > int(maxRetryWait/time.Second) {
			return 0
		}
		if e.RetryAfter <= 0 {
			return maxRetryWait
		}
		return time.Duration(e.RetryAfter) * time.Second
	}
	if method == "getMe" && (e.transientRead || e.ErrorCode >= 500 && e.ErrorCode < 600) {
		return 250 * time.Millisecond << attempt
	}
	return 0
}

func (c *Client) callQueued(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	result, err := c.doCall(ctx, method, payload)
	apiErr, ok := err.(*APIError)
	if !ok || !apiErr.IsRateLimited() {
		return result, err
	}
	return nil, &common.DeferredError{Until: time.Now().Add(apiErr.retryAfterDuration()), Reason: "Telegram rate limit", HoldRecipient: true}
}

func (e *APIError) retryAfterDuration() time.Duration {
	seconds := int64(e.RetryAfter)
	if seconds <= 0 {
		seconds = int64(maxRetryWait / time.Second)
	}
	return time.Duration(min(seconds, math.MaxInt64/int64(time.Second))) * time.Second
}

// doCallTimeout bounds a single HTTP round trip to Telegram so a stalled
// connection can't hang a request-handling path indefinitely — this bot is
// webhook-driven (no getUpdates long-polling call ever goes through here),
// so every method this client calls is expected to complete quickly.
// context.WithTimeout takes the earlier of this and any deadline the caller
// already set, so it only ever tightens, never loosens, an existing one.
// A var, not a const, so a test can shrink it rather than waiting
// out a 15s stall.
var doCallTimeout = 15 * time.Second

// This marker is only valid before transport, or after a definite refusal.
type notSentError struct{ error }

func (e *notSentError) Unwrap() error { return e.error }

func (c *Client) postCall(method string, req *http.Request) (*http.Response, error) {
	client := c.httpClient
	if method == "sendPoll" {
		// A redirect can replay the POST outside the publication claim.
		direct := *client
		direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &direct
	}
	resp, err := client.Do(req)
	if err != nil {
		// Never include err.Error() here — it can contain the request URL,
		// which contains the bot token.
		return nil, &APIError{Method: method, Message: fmt.Sprintf("telegram %s request failed", method), transientRead: true}
	}

	if method == "sendPoll" && (resp.StatusCode >= 500 || resp.StatusCode/100 == 3) {
		// An intermediary error body cannot authorize a fallback send.
		_ = resp.Body.Close()
		return nil, &APIError{Method: method, Message: "unconfirmed Telegram poll response"}
	}
	return resp, nil
}

func (c *Client) doCall(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	dest := messageDestination(method, payload)
	if err := c.pace(ctx, dest); err != nil {
		if _, ok := err.(*APIError); ok {
			return nil, err
		}
		return nil, &notSentError{err}
	}
	if strings.TrimSpace(c.config.Token) == "" {
		return nil, &notSentError{&APIError{Method: method, Message: "telegram token is not configured"}}
	}

	body, contentType, err := encodeCallPayload(payload)
	if err != nil {
		return nil, &notSentError{&APIError{Method: method, Message: fmt.Sprintf("encode %s payload failed", method)}}
	}

	ctx, cancel := context.WithTimeout(ctx, doCallTimeout)
	defer cancel()

	url := fmt.Sprintf("%s/bot%s/%s", c.config.BaseURL, c.config.Token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return nil, &notSentError{&APIError{Method: method, Message: fmt.Sprintf("build %s request failed", method)}}
	}
	req.Header.Set("Content-Type", contentType)

	if err := ctx.Err(); err != nil {
		return nil, &notSentError{err}
	}
	resp, err := c.postCall(method, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	transient := resp.StatusCode < 400 || resp.StatusCode >= 500
	respBody, err := io.ReadAll(resp.Body)
	if err != nil || len(respBody) == 0 {
		return nil, &APIError{Method: method, Message: fmt.Sprintf("empty response from %s", method), transientRead: transient}
	}

	var envelope apiEnvelope
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return nil, &APIError{Method: method, Message: fmt.Sprintf("telegram %s returned an unparseable response", method), transientRead: transient}
	}
	if !envelope.OK {
		apiErr := &APIError{Method: method, Message: fmt.Sprintf("telegram %s failed: %s", method, envelope.Description), ErrorCode: envelope.ErrorCode, transientRead: transient && envelope.ErrorCode == 0}
		if envelope.Parameters != nil {
			apiErr.RetryAfter = envelope.Parameters.RetryAfter
			apiErr.MigrateToChatID = envelope.Parameters.MigrateToChatID
		}
		c.throttle(ctx, dest, apiErr)
		return nil, apiErr
	}
	return envelope.Result, nil
}

// SendPhoto uploads imgData (e.g. a chart PNG) as a photo message — the one
// call in this client that sends binary content rather than a JSON payload,
// since Telegram's sendPhoto only accepts an actual file upload, a URL, or
// a previously-seen file_id, and a freshly rendered chart has none of the
// latter two. No retry-on-429 loop (unlike Call): a chart is generated
// on demand from a button tap, so the simplest recovery from a rate limit
// is the same tap again, not a hidden multi-second wait inside the request
// that handled it.
func (c *Client) SendPhoto(ctx context.Context, chatID int64, filename string, imgData []byte, caption string, topicID *int64) error {
	if p := surfaceFrom(ctx); p != nil && p.chatID == chatID && p.menu != nil {
		raw, err := json.Marshal(map[string]any{"image": "data:image/png;base64," + base64.StdEncoding.EncodeToString(imgData), "text": caption})
		p.menu.Messages = append(p.menu.Messages, raw)
		return err
	}

	if err := c.pace(ctx, chatID); err != nil {
		return err
	}
	if strings.TrimSpace(c.config.Token) == "" {
		return &APIError{Method: "sendPhoto", Message: "telegram token is not configured"}
	}

	fields := photoSurfaceFields(ctx, chatID)
	if silent, ok := ctx.Value(silentChatKey{}).(int64); ok && silent == chatID && silent != 0 {
		if fields == nil {
			fields = map[string]any{}
		}
		fields["disable_notification"] = true
	}
	body, contentType, err := buildSendPhotoForm(chatID, filename, imgData, caption, topicID, fields)
	if err != nil {
		return err
	}
	return c.postSendPhoto(ctx, chatID, body, contentType)
}

// buildSendPhotoForm encodes sendPhoto's multipart/form-data body: every
// scalar field Telegram accepts alongside the upload itself, plus the image
// bytes as the "photo" file part.
func buildSendPhotoForm(chatID int64, filename string, imgData []byte, caption string, topicID *int64, extra ...map[string]any) (*bytes.Buffer, string, error) {
	encodeErr := &APIError{Method: "sendPhoto", Message: "encode sendPhoto form failed"}

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("chat_id", strconv.FormatInt(chatID, 10)); err != nil {
		return nil, "", encodeErr
	}
	if caption != "" {
		if err := w.WriteField("caption", caption); err != nil {
			return nil, "", encodeErr
		}
		if err := w.WriteField("parse_mode", "HTML"); err != nil {
			return nil, "", encodeErr
		}
	}
	if topicID != nil {
		if err := w.WriteField("message_thread_id", strconv.FormatInt(*topicID, 10)); err != nil {
			return nil, "", encodeErr
		}
	}
	for _, fields := range extra {
		for key, value := range fields {
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, "", encodeErr
			}
			if err := w.WriteField(key, string(encoded)); err != nil {
				return nil, "", encodeErr
			}
		}
	}
	part, err := w.CreateFormFile("photo", filename)
	if err != nil {
		return nil, "", encodeErr
	}
	if _, err := part.Write(imgData); err != nil {
		return nil, "", encodeErr
	}
	if err := w.Close(); err != nil {
		return nil, "", encodeErr
	}
	return &body, w.FormDataContentType(), nil
}

// postSendPhoto does the actual HTTP round trip and envelope parsing —
// split out of SendPhoto only to keep that function's own complexity below
// the linter's threshold; the two are never called separately.
func (c *Client) postSendPhoto(ctx context.Context, chatID int64, body *bytes.Buffer, contentType string) error {
	ctx, cancel := context.WithTimeout(ctx, doCallTimeout)
	defer cancel()

	url := fmt.Sprintf("%s/bot%s/sendPhoto", c.config.BaseURL, c.config.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return &APIError{Method: "sendPhoto", Message: "build sendPhoto request failed"}
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Never include err.Error() here — it can contain the request URL,
		// which contains the bot token.
		return &APIError{Method: "sendPhoto", Message: "telegram sendPhoto request failed"}
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil || len(respBody) == 0 {
		return &APIError{Method: "sendPhoto", Message: "empty response from sendPhoto"}
	}
	var envelope apiEnvelope
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return &APIError{Method: "sendPhoto", Message: "telegram sendPhoto returned an unparseable response"}
	}
	if !envelope.OK {
		apiErr := &APIError{Method: "sendPhoto", Message: fmt.Sprintf("telegram sendPhoto failed: %s", envelope.Description), ErrorCode: envelope.ErrorCode}
		if envelope.Parameters != nil {
			apiErr.RetryAfter = envelope.Parameters.RetryAfter
			apiErr.MigrateToChatID = envelope.Parameters.MigrateToChatID
		}
		c.throttle(ctx, chatID, apiErr)
		return apiErr
	}
	return nil
}

type CopyTextButton struct {
	Text string `json:"text"`
}

type InlineButton struct {
	back         bool
	CopyText     *CopyTextButton `json:"copy_text,omitempty"`
	Text         string          `json:"text"`
	CallbackData *string         `json:"callback_data,omitempty"`
	URL          *string         `json:"url,omitempty"`
	Style        string          `json:"style,omitempty"`
	Disabled     *struct{}       `json:"disabled,omitempty"`
	// WebApp opens a Telegram Mini App inside the client instead of
	// leaving for a browser. Telegram only accepts it on buttons in a
	// private chat, and only over HTTPS.
	WebApp *WebAppInfo `json:"web_app,omitempty"`
}

// WebAppInfo is Telegram's own pointer to a Mini App's page.
type WebAppInfo struct {
	URL string `json:"url"`
}

type InlineKeyboard struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
	ForceReply     bool             `json:"force_reply,omitempty"`
}

// webAppButton opens the Mini App. Private chats only: Telegram refuses a
// web_app button in a group, and a button that silently does nothing is
// worse than no button.
func webAppButton(text, url string) InlineButton {
	return InlineButton{Text: text, WebApp: &WebAppInfo{URL: url}}
}

func disabledButton(text string) InlineButton { return InlineButton{Text: text, Disabled: &struct{}{}} }

func button(text, callbackData string) InlineButton {
	cd := callbackData
	b := InlineButton{Text: text, CallbackData: &cd}
	switch {
	case strings.HasPrefix(callbackData, "unsubok:"), strings.HasPrefix(callbackData, "access:remove:"):
		b.Style = "danger"
	case strings.HasPrefix(callbackData, "subscribe:"), strings.HasPrefix(callbackData, "ask:send:"), strings.HasPrefix(callbackData, "cfg:survey:send:"), strings.HasPrefix(callbackData, "access:apply:"), strings.HasPrefix(callbackData, "access:i:"):
		b.Style = "success"
	case callbackData == "g:matches", strings.HasPrefix(callbackData, "ask:review:"):
		b.Style = "primary"
	}
	return b
}

func primaryLink(text, url string) InlineButton {
	b := urlButton(text, url)
	b.Style = "primary"
	return b
}

// urlButton opens url in the user's browser/Telegram client instead of
// firing a callback_query — used for t.me deep links (see dmDeepLink),
// since a bot can't programmatically open a chat on the user's behalf.
func urlButton(text, url string) InlineButton {
	u := url
	return InlineButton{Text: text, URL: &u}
}
