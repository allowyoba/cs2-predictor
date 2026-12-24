package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

// escapeHTML makes s safe to interpolate into an HTML parse_mode message.
// Telegram's HTML mode only requires escaping these three characters (unlike
// full HTML) — anything else is rendered literally. Every piece of
// user-controlled text reaching a message (team/event names, chat titles,
// display names) MUST go through this before interpolation, since an
// unescaped '<' or '>' would either break the message's formatting or make
// Telegram reject the send outright as an unclosed/unknown tag.
func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

// bold/italic/code wrap already-escaped text in Telegram's HTML tags — kept
// as tiny named helpers rather than inline fmt.Sprintf calls so renderers
// read as "bold(x)" instead of a wall of "<b>%s</b>".
func nativeTime(at time.Time, fallback string) string {
	return fmt.Sprintf(`<tg-time unix="%d" format="dt">%s</tg-time>`, at.Unix(), escapeHTML(fallback))
}

func bold(s string) string   { return "<b>" + s + "</b>" }
func italic(s string) string { return "<i>" + s + "</i>" }
func code(s string) string   { return "<code>" + s + "</code>" }

// link wraps already-escaped label in an anchor. The href is escaped more
// strictly than escapeHTML does, because a bare quote inside the attribute
// would break out of it and make Telegram reject the whole message — URLs
// here come from a data provider, not from us.
func link(url, label string) string {
	return `<a href="` + strings.ReplaceAll(escapeHTML(url), `"`, "&quot;") + `">` + label + "</a>"
}

// paginationRow renders a "‹ page/total ›" navigation row for a paged list:
// "‹"/"›" only when a neighboring page exists either side, nil when there's
// only one page to show at all. dataFor builds the callback data for a given
// zero-based page number; counter is the already-localized "N / M" label.
func paginationRow(page, totalPages int, counter string, dataFor func(page int) string) []InlineButton {
	if totalPages <= 1 {
		return nil
	}
	var nav []InlineButton
	if page > 0 {
		nav = append(nav, button("‹", dataFor(page-1)))
	}
	nav = append(nav, button(counter, "noop"))
	if page+1 < totalPages {
		nav = append(nav, button("›", dataFor(page+1)))
	}
	return nav
}

// managedScreenContext keeps the selected group visible on every screen
// rendered inside the DM management panel. Group-chat rendering is left
// unchanged. Screens that already carry the group header aren't prefixed
// a second time.
func managedScreenContext(target replyTarget, settings chat.Settings, text string) string {
	if target.chatID == settings.ChatID || strings.HasPrefix(text, "🎮 ") {
		return text
	}
	return "🎮 " + bold(escapeHTML(settings.Title)) + "\n" + text
}

// replyTarget is where a rendered view goes: sendTarget posts a brand-new
// message (a /command has nothing to edit yet); editTarget rewrites an
// existing message in place. Editing in place is what stops inline-keyboard
// navigation (menu -> submenu -> submenu) from leaving a trail of one new
// message per click — the same "screen" just updates as you navigate,
// matching how a well-behaved Telegram bot behaves.
type replyTarget struct {
	chatID    common.ChatID
	messageID *int64 // set => edit this message; nil => send a new one
	topicID   *int64 // only consulted when sending new (messageID == nil)
}

func sendTarget(chatID common.ChatID, topicID *int64) replyTarget {
	return replyTarget{chatID: chatID, topicID: topicID}
}

// editTargetFromCallback builds a target that edits the message a callback
// query's button was attached to — always in cb.Message.Chat, the chat that
// message lives in, which is NOT necessarily the chat the tapped
// action logically operates on: a DM admin session dispatches group-chat
// callback data (settings:*, subscribe:*, ...) from inside a private chat,
// so the message being edited lives in the DM even though settings.ChatID
// is the managed group. fallbackChatID is used only in the defensive case
// where the callback somehow carries no message at all (handleCallback
// already returns early in that case, so this path isn't expected to run).
func editTargetFromCallback(cb *CallbackQuery, fallbackChatID common.ChatID) replyTarget {
	if cb == nil || cb.Message == nil {
		return sendTarget(fallbackChatID, nil)
	}
	if messageHasCard(cb.Message) {
		return sendTarget(common.ChatID{Value: cb.Message.Chat.ID}, cb.Message.MessageThreadID)
	}
	id := cb.Message.MessageID
	return replyTarget{chatID: common.ChatID{Value: cb.Message.Chat.ID}, messageID: &id, topicID: cb.Message.MessageThreadID}
}

// respond renders text (already HTML-escaped/formatted by the caller) and
// an optional keyboard to target. Editing that fails because the message
// can't be edited anymore (deleted, older than 48h, ...) falls back
// to sending a new message rather than surfacing an error the user can't
// act on; editing that fails because the content is byte-identical to what
// is already there (a double-tap on the same button) is treated as success.
func (h *UpdateHandler) respond(ctx context.Context, target replyTarget, text string, keyboard *InlineKeyboard) error {
	if target.messageID == nil {
		return h.send(ctx, target.chatID, text, keyboard, target.topicID)
	}
	h.scopeKeyboard(ctx, keyboard)

	payload := map[string]any{
		"chat_id": target.chatID.Value, "message_id": *target.messageID,
		"text": text, "parse_mode": "HTML",
		// Screens are dense lists; an auto-preview of whichever link
		// happens to come first (a stream, say) would dwarf them.
		"link_preview_options": map[string]any{"is_disabled": true},
	}
	if keyboard != nil {
		payload["reply_markup"] = *keyboard
	}
	_, err := h.Client.Call(ctx, "editMessageText", payload)
	if err == nil {
		h.touchMenu(ctx, target.chatID, *target.messageID)
		return nil
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.IsNotModified() {
			return nil
		}
		if apiErr.IsEditUnavailable() {
			return h.send(ctx, target.chatID, text, keyboard, target.topicID)
		}
	}
	return err
}

// scopeKeyboard stamps the ambient callback scope (see callbackdata.go)
// onto every button about to go out. Applied here at the send boundary,
// once, so no individual screen renderer has to know whether it's being
// drawn into a group or into someone's DM admin panel. Mutates in place:
// every caller builds its keyboard immediately before sending it.
func (h *UpdateHandler) scopeKeyboard(ctx context.Context, keyboard *InlineKeyboard) {
	category, _ := ctx.Value(settingsCategoryKey{}).(string)
	if category != "" && keyboard != nil {
		for i, row := range keyboard.InlineKeyboard {
			for j, item := range row {
				if item.CallbackData != nil && *item.CallbackData == "menu:settings" {
					data := "settings:section:" + category
					keyboard.InlineKeyboard[i][j].CallbackData = &data
				}
			}
		}
	}

	scope := callbackScopeFrom(ctx)
	if dropped := scope.applyToKeyboard(keyboard); dropped > 0 {
		loggerFrom(ctx, h.Log).Warn("oversized callback replaced with expiry notice", "buttons", dropped)
	}
}

// send posts text/keyboard as a brand-new sendMessage.
func (h *UpdateHandler) send(ctx context.Context, chatID common.ChatID, text string, keyboard *InlineKeyboard, topicID *int64) error {
	h.scopeKeyboard(ctx, keyboard)
	payload := map[string]any{"chat_id": chatID.Value, "text": text, "parse_mode": "HTML",
		"link_preview_options": map[string]any{"is_disabled": true}}
	if keyboard != nil {
		payload["reply_markup"] = *keyboard
	}
	if topicID != nil {
		payload["message_thread_id"] = *topicID
	}
	raw, err := h.Client.Call(ctx, "sendMessage", payload)
	if err == nil {
		h.trackMenu(ctx, chatID, raw, keyboard)
	}
	return err
}

func editMessageButtons(ctx context.Context, client *Client, chatID, messageID int64, buttons [][]InlineButton) (json.RawMessage, error) {
	return client.Call(ctx, "editMessageReplyMarkup", map[string]any{
		"chat_id": chatID, "message_id": messageID, "reply_markup": InlineKeyboard{InlineKeyboard: buttons},
	})
}

// toast answers a callback query with a small popup notification (Telegram
// shows `text` briefly over the chat) instead of posting a new chat
// message — the native, low-friction way to confirm a lightweight action (a
// settings toggle, an unsubscribe) without cluttering the chat history.
func (h *UpdateHandler) toast(ctx context.Context, callbackID, text string) error {
	_, err := h.Client.Call(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackID, "text": text,
	})
	return err
}

// alert is toast's modal sibling: Telegram shows it as a dialog the user
// must dismiss, and — importantly for group chats — only to the person who
// tapped. It's the one genuinely private surface a bot has inside a group,
// so it carries anything meant for one member's eyes, such as the
// "this menu belongs to someone else" refusal (see scopeKeyboard).
func (h *UpdateHandler) alert(ctx context.Context, callbackID, text string) error {
	_, err := h.Client.Call(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackID, "text": text, "show_alert": true,
	})
	return err
}

// backButton is the "go back up one level" button appended to every
// submenu; data is the parent menu's own routeCallback data string. The
// label comes from the bundle like every other button label, so it stays
// in one place and tests can assert on the key rather than the rendered
// text.
func (h *UpdateHandler) promptKeyboard(ctx context.Context, locale common.LocaleCode, back string) *InlineKeyboard {
	keyboard := &InlineKeyboard{ForceReply: true, InlineKeyboard: [][]InlineButton{{h.backButton(locale, back)}}}
	h.scopeKeyboard(ctx, keyboard)
	return keyboard
}

func (h *UpdateHandler) backButton(locale common.LocaleCode, data string) InlineButton {
	b := button(h.Texts.Get("nav.back", locale), data)
	b.back = true
	return b
}

// refuse says no and leaves a way out.
//
// A refusal used to be posted with no keyboard at all. Because a callback
// edits the message it was tapped on, that replaced whatever screen the
// person was looking at with a dead end: no buttons, nothing to go back
// to, and the only escape a command typed from memory. Saying no isn't a
// reason to strand somebody.
func (h *UpdateHandler) refuse(ctx context.Context, target replyTarget, locale common.LocaleCode, backData string) error {
	common.DenyNavigation(ctx)
	if backData == "" {
		backData = "hub:root"
	}
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, backData)}}}
	return h.respond(ctx, target, h.Texts.Get("error.forbidden", locale), kb)
}

func messageHasCard(m *Message) bool {
	for _, field := range []json.RawMessage{m.Widget, m.Photo, m.Animation} {
		if len(field) > 0 && string(field) != "null" && string(field) != "[]" {
			return true
		}
	}
	return false
}

// Keep a failed group action visible only to the person who tapped.
func (h *UpdateHandler) callbackFeedback(ctx context.Context, id string, locale common.LocaleCode, err error) error {
	switch navigationResult(nil, err) {
	case "denied":
		return h.alert(ctx, id, h.Texts.Get("error.forbidden", locale))
	case "invalid":
		return h.expiredButton(ctx, id, locale)
	default:
		_ = h.alert(ctx, id, h.Texts.Get("error.generic", locale))
		return err
	}
}

func (h *UpdateHandler) expiredButton(ctx context.Context, id string, locale common.LocaleCode) error {
	common.InvalidateNavigation(ctx)
	return h.toast(ctx, id, h.Texts.Get("callback.expired", locale))
}

func (h *UpdateHandler) unavailableGroup(ctx context.Context, target replyTarget, locale common.LocaleCode) error {
	common.DenyNavigation(ctx)
	return h.personalMenuNotice(ctx, target, locale, h.Texts.Get("callback.group_unavailable", locale))
}

func (h *UpdateHandler) personalMenuNotice(ctx context.Context, target replyTarget, locale common.LocaleCode, text string) error {
	ctx = withCallbackScope(ctx, callbackScope{})
	back := button(h.Texts.Get("callback.personal_menu", locale), "pstats:menu")
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: [][]InlineButton{{back}}})
}
