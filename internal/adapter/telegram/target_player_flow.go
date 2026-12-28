package telegram

import (
	"context"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

// The player follow flow shares the team flow's search and unsubscribe pattern.
// RosterSync supplies canonical players, so a follow tracks a person rather than a
// nickname string.
// requestPlayerSearch prompts for a nickname, the same ForceReply pattern the
// team and tournament searches use.
func (h *UpdateHandler) requestPlayerSearch(ctx context.Context, cb *CallbackQuery, settings chat.Settings) error {
	ctx = promptPresentation(ctx, cb)
	text := h.Texts.Get("targets.search_player_prompt", settings.Locale) + "\n" + mentionHTML(cb.From)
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

func isPlayerSearchReply(msg *Message, locale common.LocaleCode, texts *Texts) bool {
	if msg == nil || msg.ReplyToMessage == nil || msg.ReplyToMessage.Text == nil {
		return false
	}
	return matchesSearchPrompt(msg, locale, texts, "targets.search_player_prompt")
}

// searchPlayers mirrors searchTargets, including replying into msg.Chat
// rather than settings.ChatID — see searchEvents's doc comment for why.
func (h *UpdateHandler) searchPlayers(ctx context.Context, msg *Message, settings chat.Settings, rawQuery string) error {
	if msg.From == nil {
		return newValidationError("message.from is required")
	}
	if err := h.requirePermission(ctx, settings.ChatID, common.UserID{Value: msg.From.ID}, chat.PermissionManageMatches); err != nil {
		return err
	}
	replyChatID := common.ChatID{Value: msg.Chat.ID}
	query := strings.TrimSpace(rawQuery)
	if len([]rune(query)) < 2 {
		return h.sendText(ctx, replyChatID, h.Texts.Get("targets.search_player_hint", settings.Locale), msg.MessageThreadID)
	}
	if h.Rosters == nil {
		return newValidationError("player catalogue unavailable")
	}
	found, err := h.Rosters.SearchPlayers(ctx, query, maxTargetSearchResults, settings.EnabledGames)
	if err != nil {
		return err
	}

	subscribed, err := h.followedTargetIDs(ctx, settings.ChatID, subscription.TargetPlayer)
	if err != nil {
		return err
	}

	var rows [][]InlineButton
	for _, p := range found {
		label := truncate(playerLabel(p), 48)
		if subscribed[p.ID.Value.String()] {
			label = "✅ " + label
		}
		rows = append(rows, []InlineButton{button(label, cbPlayerSubscribe(p.ID))})
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("targets.search_by_nickname", settings.Locale), "fl:psearch")}, []InlineButton{h.backButton(settings.Locale, "fl:pbrowse:0")})

	body := bold(escapeHTML(query)) + "\n\n" + h.Texts.Get("targets.search_player_pick_prompt", settings.Locale)
	if len(found) == 0 {
		body = bold(escapeHTML(query)) + "\n\n" + h.Texts.Get("targets.search_player_empty", settings.Locale)
	}
	ctx = withCallbackScope(ctx, chatScope(settings.ChatID))
	body = managedScreenContext(sendTarget(replyChatID, msg.MessageThreadID), settings, body)
	return h.sendTextWithKeyboard(ctx, replyChatID, body, InlineKeyboard{InlineKeyboard: rows}, msg.MessageThreadID)
}

// playerLabel is the nickname, with the real name in brackets when it is
// known — two people share a handle often enough that the nickname alone is
// not always enough to pick between them.
func playerLabel(p competition.Player) string {
	if p.FullName == "" {
		return p.Nickname
	}
	return p.Nickname + " (" + p.FullName + ")"
}

// followedTargetIDs is the set of target ids this chat already follows of one
// kind, so a search result can be shown as already-followed rather than
// hidden — "follow again" is a no-op worth showing, not a result worth
// removing.
func (h *UpdateHandler) followedTargetIDs(ctx context.Context, chatID common.ChatID, kind subscription.TargetKind) (map[string]bool, error) {
	out := map[string]bool{}
	if h.Targets == nil {
		return out, nil
	}
	subs, err := h.Targets.TargetSubscriptions(ctx, chatID)
	if err != nil {
		return nil, err
	}
	for _, s := range subs {
		if s.Kind == kind && s.Active {
			out[s.TargetID] = true
		}
	}
	return out, nil
}

func cbPlayerSubscribe(id common.PlayerID) string {
	return "fl:v:P:" + compactUUID(id.Value)
}
