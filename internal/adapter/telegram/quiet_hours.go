package telegram

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// Quiet hours defer proactive announcements, digests and recaps until the chat's quiet
// window ends; messages aren't dropped.
//
// Polls, pre-close reminders, requested replies and operational alerts bypass this
// delay: their timing matters.

// quietHoursPublisher defers its inner publisher's messages while the
// target chat is inside its window.
type quietHoursPublisher struct {
	inner common.OutboxPublisher
	chats chat.Repository
	clock common.Clock
}

// WithQuietHours wraps a publisher so its messages respect the target
// chat's window.
func WithQuietHours(inner common.OutboxPublisher, chats chat.Repository, clock common.Clock) common.OutboxPublisher {
	return &quietHoursPublisher{inner: inner, chats: chats, clock: clock}
}

func (p *quietHoursPublisher) Supports(eventType string) bool { return p.inner.Supports(eventType) }

func (p *quietHoursPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	// A correction under an existing poll is silent and can expire overnight.
	if message.Type == common.PollScheduleEvent {
		return p.inner.Publish(ctx, message)
	}
	// Every chat-targeted payload carries its chat id under the same name;
	// nothing else about the payload matters here, so only that is read.
	var envelope struct {
		ChatID int64 `json:"chatId"`
	}
	if err := json.Unmarshal([]byte(message.Payload), &envelope); err != nil || envelope.ChatID == 0 {
		// Undecodable or not addressed to a chat: not this decorator's
		// business. The inner publisher will report a real problem better
		// than a guess here would.
		return p.inner.Publish(ctx, message)
	}
	settings, err := p.chats.Find(ctx, common.ChatID{Value: envelope.ChatID})
	if err != nil || settings == nil {
		return p.inner.Publish(ctx, message)
	}
	ctx = context.WithValue(ctx, deliveryChatKey{}, settings)
	if until, quiet := settings.QuietUntil(p.clock.Now()); quiet {
		if settings.QuietSilent {
			return p.inner.Publish(silentDelivery(ctx, envelope.ChatID), message)
		}
		if settings.MatchUpdatesImmediate && (message.Type == "telegram.match-result" || strings.HasPrefix(message.Type, "telegram.poll-")) {
			return p.inner.Publish(ctx, message)
		}
		return common.Deferred(until, "quiet hours")
	}
	return p.inner.Publish(ctx, message)
}

type deliveryChatKey struct{}

func deliveryChat(ctx context.Context, store chat.Repository, id common.ChatID) (*chat.Settings, error) {
	if cached, ok := ctx.Value(deliveryChatKey{}).(*chat.Settings); ok && cached != nil && cached.ChatID == id {
		return cached, nil
	}
	return store.Find(ctx, id)
}

type silentChatKey struct{}

func silentDelivery(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, silentChatKey{}, id)
}

func silentPayload(ctx context.Context, method string, payload any) any {
	id, ok := ctx.Value(silentChatKey{}).(int64)
	if !ok || id == 0 || id != chatIDFromPayload(payload) {
		return payload
	}
	switch method {
	case "sendMessage", "sendPoll", "sendPhoto", "sendAnimation", "sendRichMessage", "sendDocument", "sendVideo", "sendMediaGroup":
		if fields, ok := payload.(map[string]any); ok {
			copy := maps.Clone(fields)
			copy["disable_notification"] = true
			return copy
		}
	}
	return payload
}

// --- the screen ---

// Append presets only. Existing Telegram buttons store their index.
var quietPresets = []struct{ from, to int }{
	{22 * 60, 8 * 60},
	{23 * 60, 8 * 60},
	{0, 9 * 60},
	{1 * 60, 7 * 60},
	{0, 7 * 60},
}

func cbQuietPreset(index int) string { return "cfg:quiet:" + strconv.Itoa(index) }

// formatQuietWindow renders a window the way the buttons show it.
func formatQuietWindow(from, to int) string {
	render := func(m int) string {
		return pad2(m/60) + ":" + pad2(m%60)
	}
	return render(from) + "–" + render(to)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// quietHoursLabel is the settings-menu row: the window, or "off".
func (h *UpdateHandler) quietHoursLabel(settings chat.Settings) string {
	state := h.Texts.Get("settings.quiet_off", settings.Locale)
	if settings.QuietHoursSet() {
		state = formatQuietWindow(*settings.QuietFromMinute, *settings.QuietToMinute)
	}
	return h.Texts.Get("settings.quiet_label", settings.Locale, state)
}

func (h *UpdateHandler) quietHoursView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	rows := make([][]InlineButton, 0, len(quietPresets)+3)
	for i, preset := range quietPresets {
		label := formatQuietWindow(preset.from, preset.to)
		if settings.QuietHoursSet() && *settings.QuietFromMinute == preset.from && *settings.QuietToMinute == preset.to {
			label = "✓ " + label
		}
		rows = append(rows, []InlineButton{button(label, cbQuietPreset(i))})
	}
	offLabel := h.Texts.Get("settings.quiet_off", settings.Locale)
	if !settings.QuietHoursSet() {
		offLabel = "✓ " + offLabel
	}
	rows = append(rows,
		[]InlineButton{button(offLabel, cbQuietPreset(-1))},
		[]InlineButton{h.ruleButton("quiet_silent", settings.QuietSilent, settings.Locale)},
		[]InlineButton{h.backButton(settings.Locale, "cfg:notify")},
	)
	text := bold(escapeHTML(h.quietHoursLabel(settings))) + "\n\n" +
		h.Texts.Get("settings.quiet_hint", settings.Locale, code(escapeHTML(settings.Timezone)))
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

// setQuietHours applies one preset, or clears the window entirely.
func (h *UpdateHandler) setQuietHours(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, raw string) (bool, error) {
	index, err := strconv.Atoi(raw)
	if err != nil || index < -1 || index >= len(quietPresets) {
		return false, newValidationError("invalid quiet hours choice %q", raw)
	}
	var fromMinute, toMinute *int
	var state string
	if index < 0 {
		state = "off"
	} else {
		from, to := quietPresets[index].from, quietPresets[index].to
		fromMinute, toMinute = &from, &to
		state = formatQuietWindow(from, to)
	}
	changed := false
	settings, err = chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		if fromMinute == nil && !next.QuietHoursSet() {
			return false
		}
		if fromMinute != nil && next.QuietHoursSet() && *next.QuietFromMinute == *fromMinute && *next.QuietToMinute == *toMinute {
			return false
		}
		next.QuietFromMinute, next.QuietToMinute = fromMinute, toMinute
		changed = true
		return true
	})
	if err != nil {
		return false, err
	}
	if changed {
		h.logAdminAction(ctx, settings.ChatID, &cb.From, "quiet_hours", state)
	}
	if index < 0 {
		state = h.Texts.Get("settings.quiet_off", settings.Locale)
	}
	if err := h.toast(ctx, cb.ID, "✅ "+state); err != nil {
		return false, err
	}
	return true, h.quietHoursView(ctx, target, settings)
}
