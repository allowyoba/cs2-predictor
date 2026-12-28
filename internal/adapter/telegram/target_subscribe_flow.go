package telegram

import (
	"context"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

// Search, follow and manage a chat's team subscriptions.

const maxTargetSearchResults = 20

// targetsMenu manages team and player subscriptions from the group home.
func (h *UpdateHandler) targetsMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	// The lists come first and the typing second: picking from what is
	// there asks less of the reader than knowing how a handle is
	// spelled, and this menu used to offer only the latter.
	back := "g:home"
	if target.chatID.Value > 0 {
		back = "cfg:section:tournaments"
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("targets.follow_team", settings.Locale), "fl:browse:0")},
		{button(h.Texts.Get("targets.follow_player", settings.Locale), "fl:pbrowse:0")},
		{button(h.Texts.Get("targets.mine", settings.Locale), "fl:mine")},
		{h.backButton(settings.Locale, back)},
	}
	text := bold(escapeHTML(h.Texts.Get("targets.title", settings.Locale))) + "\n\n" + h.Texts.Get("targets.explainer", settings.Locale)
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

// requestTargetSearch prompts for a team name via ForceReply, the same
// pattern requestEventSearch uses (see its doc comment for why selective
// needs the mention).
func (h *UpdateHandler) requestTargetSearch(ctx context.Context, cb *CallbackQuery, settings chat.Settings) error {
	ctx = promptPresentation(ctx, cb)
	text := h.Texts.Get("targets.search_prompt", settings.Locale) + "\n" + mentionHTML(cb.From)
	payload := map[string]any{
		"chat_id":      cb.Message.Chat.ID,
		"text":         text,
		"parse_mode":   "HTML",
		"reply_markup": h.promptKeyboard(ctx, settings.Locale, "admin:targets"),
	}
	if cb.Message != nil && cb.Message.MessageThreadID != nil {
		payload["message_thread_id"] = *cb.Message.MessageThreadID
	}
	_, err := h.Client.Call(ctx, "sendMessage", payload)
	return err
}

func isTargetSearchReply(msg *Message, locale common.LocaleCode, texts *Texts) bool {
	if msg == nil || msg.ReplyToMessage == nil || msg.ReplyToMessage.Text == nil {
		return false
	}
	return matchesSearchPrompt(msg, locale, texts, "targets.search_prompt")
}

// searchTargets mirrors searchEvents: replies into msg.Chat (not necessarily
// settings.ChatID — see searchEvents's doc comment), listing teams already
// followed as already-subscribed rather than hiding them, since "follow
// again" is a no-op worth showing rather than a result worth removing.
func (h *UpdateHandler) searchTargets(ctx context.Context, msg *Message, settings chat.Settings, rawQuery string) error {
	if msg.From == nil {
		return newValidationError("message.from is required")
	}
	if err := h.requirePermission(ctx, settings.ChatID, common.UserID{Value: msg.From.ID}, chat.PermissionManageMatches); err != nil {
		return err
	}
	replyChatID := common.ChatID{Value: msg.Chat.ID}
	query := strings.TrimSpace(rawQuery)
	if len([]rune(query)) < 2 {
		return h.sendText(ctx, replyChatID, h.Texts.Get("targets.search_hint", settings.Locale), msg.MessageThreadID)
	}
	if h.Catalog == nil {
		return newValidationError("catalog unavailable")
	}
	found, err := h.Catalog.SearchTeams(ctx, query, maxTargetSearchResults, settings.EnabledGames)
	if err != nil {
		return err
	}

	subscribed := map[string]bool{}
	if h.Targets != nil {
		subs, err := h.Targets.TargetSubscriptions(ctx, settings.ChatID)
		if err != nil {
			return err
		}
		for _, s := range subs {
			if s.Kind == subscription.TargetTeam && s.Active {
				subscribed[s.TargetID] = true
			}
		}
	}

	var rows [][]InlineButton
	for _, t := range found {
		label := truncate(t.Name, 48)
		if subscribed[t.ID.Value.String()] {
			label = "✅ " + label
		}
		rows = append(rows, []InlineButton{button(label, cbTargetSubscribe(t.ID))})
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("targets.search_by_name", settings.Locale), "fl:search")}, []InlineButton{h.backButton(settings.Locale, "fl:browse:0")})

	header := bold(escapeHTML(query))
	body := header + "\n\n" + h.Texts.Get("targets.search_pick_prompt", settings.Locale)
	if len(found) == 0 {
		body = header + "\n\n" + h.Texts.Get("targets.search_empty", settings.Locale)
	}
	ctx = withCallbackScope(ctx, chatScope(settings.ChatID))
	body = managedScreenContext(sendTarget(replyChatID, msg.MessageThreadID), settings, body)
	return h.sendTextWithKeyboard(ctx, replyChatID, body, InlineKeyboard{InlineKeyboard: rows}, msg.MessageThreadID)
}

func cbTargetSubscribe(teamID common.TeamID) string {
	return "fl:v:T:" + compactUUID(teamID.Value)
}
