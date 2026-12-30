package telegram

import (
	"context"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// Turning a game on and off for a chat.
//
// Switching one ON is immediate: the chat starts seeing that game's
// tournaments, and anyone who disagrees can switch it back. Switching one
// OFF goes through the same two-manager approval an unsubscribe does, for a
// stronger version of the same reason: it silences every tournament of that
// game at once, and nothing in the chat afterwards says why the polls
// stopped. Either way the chat itself is told — a setting that changes what
// everybody sees should not change silently in a DM.

func (h *UpdateHandler) enableGame(ctx context.Context, settings chat.Settings, code competition.GameCode, actor *User) (chat.Settings, error) {
	var changed bool
	err := h.withActiveGroup(ctx, settings.ChatID, func(txCtx context.Context, current chat.Settings) error {
		settings = current
		if current.GameEnabled(code) {
			return nil
		}
		changed = true
		settings.EnabledGames = updateGameList(current.EnabledGames, code, true)
		return h.Chats.SetEnabledGames(txCtx, current.ChatID, settings.EnabledGames)
	})
	if err != nil || !changed {
		return settings, err
	}
	h.announceGameChange(ctx, settings, code, true, actor)
	if h.onboardingNeedsTournament(ctx, settings) {
		return settings, h.sendOnboardingStep(ctx, settings, "onboarding.pick_tournament", "events_", "events.add")
	}
	return settings, nil
}

func (h *UpdateHandler) announceGameChange(ctx context.Context, settings chat.Settings, code competition.GameCode, enabled bool, actor *User) {
	state := "off"
	messageKey := "games.disabled_announcement"
	if enabled {
		state = "on"
		messageKey = "games.enabled_announcement"
	}
	h.logAdminAction(ctx, settings.ChatID, actor, "games", string(code)+":"+state)

	// Best effort: the setting is already saved, and a failed announcement
	// must not make the caller think it wasn't.
	name := h.Texts.Get(gameLabelKey(code), settings.Locale)
	text := h.Texts.Get(messageKey, settings.Locale, bold(escapeHTML(name)))
	if actor != nil {
		text += "\n" + italic(escapeHTML(actor.DisplayName()))
	}
	if err := h.sendText(ctx, settings.ChatID, text, settings.DefaultTopicID); err != nil {
		loggerFrom(ctx, h.Log).Warn("game toggle announcement failed")
	}
}

func (h *UpdateHandler) reviewGameDisable(ctx context.Context, target replyTarget, settings chat.Settings, code competition.GameCode) error {
	name := h.Texts.Get(gameLabelKey(code), settings.Locale)
	text := h.Texts.Get("games.disable_review", settings.Locale, bold(escapeHTML(name)))
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("games.disable_request", settings.Locale), "cfg:games:off:"+string(code))},
		{h.backButton(settings.Locale, "cfg:games")},
	}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &kb)
}

func (h *UpdateHandler) requestGameDisable(ctx context.Context, cb *CallbackQuery, target replyTarget,
	settings chat.Settings, code competition.GameCode) (bool, error) {
	actor := common.UserID{Value: cb.From.ID}
	name := h.Texts.Get(gameLabelKey(code), settings.Locale)
	pending, _, err := h.requestApproval(ctx, chat.PendingApproval{Kind: chat.ApprovalDisableGame, ChatID: settings.ChatID, Subject: string(code), RequestedBy: actor}, name, cb.From.DisplayName())
	if err != nil {
		return false, err
	}
	if pending.RequestedBy != actor {
		return h.existingRequest(ctx, cb, settings.Locale)
	}
	token := pending.ID.String()
	bodyKey := "games.disable_pending"
	var rows [][]InlineButton
	if pending.SelfConfirmable {
		bodyKey = "games.disable_self"
		rows = append(rows, []InlineButton{button(h.Texts.Get("games.disable_confirm", settings.Locale), "unsubok:"+token)})
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("events.unsubscribe_withdraw", settings.Locale), "unsubreject:"+token)})
	text := h.Texts.Get(bodyKey, settings.Locale, bold(escapeHTML(name)))
	return false, h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) gameDisabled(ctx context.Context, cb *CallbackQuery, pending chat.PendingApproval, settings chat.Settings) (bool, error) {
	code := competition.GameCode(pending.Subject)
	h.announceGameChange(ctx, settings, code, false, &cb.From)
	name := h.Texts.Get(gameLabelKey(code), settings.Locale)
	// The requester is waiting on a screen that would otherwise just go
	// stale; tell them who closed it.
	if actor := (common.UserID{Value: cb.From.ID}); actor != pending.RequestedBy {
		text := h.Texts.Get("games.disable_request_confirmed", settings.Locale,
			bold(escapeHTML(name)), escapeHTML(cb.From.DisplayName()))
		if err := h.sendText(ctx, common.ChatID{Value: pending.RequestedBy.Value}, text, nil); err != nil {
			loggerFrom(ctx, h.Log).Warn("game disable requester notice failed")
		}
	}
	if err := h.toast(ctx, cb.ID, "✅ "+name); err != nil {
		return false, err
	}
	target := editTargetFromCallback(cb, common.ChatID{Value: cb.Message.Chat.ID})
	text := h.Texts.Get("games.disable_confirmed_by_you", settings.Locale, bold(escapeHTML(name)))
	if err := h.respond(ctx, target, managedScreenContext(target, settings, text), h.approvalExit(settings.Locale, pending.Kind)); err != nil {
		return true, err
	}
	return true, nil
}

func updateGameList(games []competition.GameCode, code competition.GameCode, include bool) []competition.GameCode {
	next := make([]competition.GameCode, 0, len(games)+1)
	for _, game := range games {
		if game != code {
			next = append(next, game)
		}
	}
	if include {
		next = append(next, code)
	}
	return next
}
