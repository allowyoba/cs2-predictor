package telegram

import (
	"context"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func (h *UpdateHandler) handlePrivateMessage(ctx context.Context, msg *Message) error {
	if msg.From == nil {
		return newValidationError("message.from is required")
	}
	if msg.Text == nil {
		return nil
	}

	text := strings.TrimSpace(*msg.Text)
	chatID := common.ChatID{Value: msg.Chat.ID}
	userID := common.UserID{Value: msg.From.ID}
	locale := h.resolveUserLocale(ctx, userID, msg.From)
	h.markDMReachable(ctx, userID)

	switch {
	case strings.HasPrefix(text, "/start "):
		if token, ok := strings.CutPrefix(text, "/start duel_"); ok {
			return h.duelScreen(ctx, sendTarget(chatID, nil), userID, locale, "duel:view:"+token)
		}
		if targetChatID, ok := parseAdminDeepLink(text); ok {
			return h.openManagedChat(ctx, sendTarget(chatID, nil), userID, locale, targetChatID)
		}
		if group, ok := parseGroupLink(text, "player_"); ok {
			return h.openPlayerDay(ctx, sendTarget(chatID, nil), userID, locale, group, 0, false)
		}
		if statsChatID, ok := parseStatsDeepLink(text); ok {
			return h.openGroupStatsInDM(ctx, sendTarget(chatID, nil), userID, locale, statsChatID)
		}
		if eventChatID, eventID, ok := parsePersonalStatsDeepLink(text); ok {
			return h.openPersonalEventStats(ctx, sendTarget(chatID, nil), userID, locale, eventChatID, eventID)
		}
		if token, ok := parseInvitationDeepLink(text); ok {
			return h.openInvitationAccept(ctx, sendTarget(chatID, nil), userID, locale, token)
		}
		return h.startLanding(ctx, sendTarget(chatID, nil), userID, locale)
	case strings.HasPrefix(text, "/start"), strings.HasPrefix(text, "/menu"):
		return h.startLanding(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/records":
		return h.seasonScreen(ctx, sendTarget(chatID, nil), userID, locale, "season:records")
	case text == "/teams" || strings.HasPrefix(text, "/teams "):
		return h.favoritesScreen(ctx, sendTarget(chatID, nil), userID, locale, "team:home", strings.TrimSpace(strings.TrimPrefix(text, "/teams")))
	case text == "/league":
		return h.seasonScreen(ctx, sendTarget(chatID, nil), userID, locale, "season:month")
	case text == "/weekly":
		return h.seasonScreen(ctx, sendTarget(chatID, nil), userID, locale, "season:week")
	case text == "/duels":
		return h.duelScreen(ctx, sendTarget(chatID, nil), userID, locale, "duel:home")
	case text == "/today":
		return h.openPlayerDay(ctx, sendTarget(chatID, nil), userID, locale, common.ChatID{}, 0, false)
	case strings.HasPrefix(text, "/stats"):
		return h.privateResultsMenu(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/admin":
		return h.adminHub(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/settings":
		return h.privateSettingsMenu(ctx, sendTarget(chatID, nil), userID, locale)
	case strings.HasPrefix(text, "/bets"):
		return h.renderPersonalBets(ctx, sendTarget(chatID, nil), userID, locale, "", nil, "", 0)
	case strings.HasPrefix(text, "/team_match_admin"):
		return h.handleCommandError(ctx, chat.Settings{ChatID: chatID, Locale: locale}, nil, text,
			h.handleTeamMatchAdminCommand(ctx, chatID, userID, locale, strings.TrimSpace(strings.TrimPrefix(text, "/team_match_admin"))))
	case strings.HasPrefix(text, "/team_matches"):
		return h.teamMatchQueueMenu(ctx, sendTarget(chatID, nil), userID, locale, 0)
	case strings.HasPrefix(text, "/paysupport"):
		return h.sendText(ctx, chatID, h.Texts.Get("donation.support", locale), nil)
	case text == "/match_diagnostics", strings.HasPrefix(text, "/match_diagnostics "):
		return h.matchDiagnostics(ctx, sendTarget(chatID, nil), userID, locale, strings.TrimSpace(strings.TrimPrefix(text, "/match_diagnostics")))
	case strings.HasPrefix(text, "/provider_status"):
		return h.providerStatusView(ctx, sendTarget(chatID, nil), userID, locale)
	case strings.HasPrefix(text, "/help"):
		back, err := h.personalRootBack(ctx, userID)
		if err != nil {
			return err
		}
		return h.helpView(ctx, sendTarget(chatID, nil), locale, back, true)
	case !strings.HasPrefix(text, "/") && h.isSuggestion(msg, locale):
		// Same reasoning as the rename reply below: user-scoped, so it
		// must work in every DM rather than only with a managed-chat
		// session open.
		return h.handleCommandError(ctx, chat.Settings{ChatID: chatID, Locale: locale}, nil, text,
			h.applySuggestionReply(ctx, msg, msg.From, locale, text))
	case !strings.HasPrefix(text, "/") && isRenameReply(msg, locale, h.Texts):
		// User-scoped, not chat-scoped — unlike the events-search reply
		// below, this must work for every DM, not only someone with an
		// active managed-chat session, so it's checked before that gate.
		return h.handleCommandError(ctx, chat.Settings{ChatID: chatID, Locale: locale}, nil, text, h.applyNicknameReply(ctx, msg, userID, locale, text))
	}

	// Everything below operates on the chat the user's DM session
	// (chat.Repository.DMSession) currently points at: the DM side of the
	// group command surface handed off here by tryRedirectToDMAdmin
	// (/events, /timezone), plus the "reply with a tournament name"
	// continuation of the events:search button (see requestEventSearch).
	// No active session falls through to the personal dashboard, same as
	// any other free text.
	settings, ok, err := h.currentManagedChat(ctx, userID)
	if err != nil {
		return err
	}
	if !ok {
		return h.privateStatsMenu(ctx, sendTarget(chatID, nil), userID, locale)
	}
	switch {
	case !strings.HasPrefix(text, "/") && isEventSearchReply(msg, settings.Locale, h.Texts):
		return h.handleCommandError(ctx, settings, nil, text, h.searchEvents(ctx, msg, settings, text))
	case !strings.HasPrefix(text, "/") && isTargetSearchReply(msg, settings.Locale, h.Texts):
		return h.handleCommandError(ctx, settings, nil, text, h.searchTargets(ctx, msg, settings, text))
	case !strings.HasPrefix(text, "/") && isPlayerSearchReply(msg, settings.Locale, h.Texts):
		return h.handleCommandError(ctx, settings, nil, text, h.searchPlayers(ctx, msg, settings, text))
	case strings.HasPrefix(text, "/events"):
		return h.handleCommandError(ctx, settings, nil, text, h.searchEvents(ctx, msg, settings, strings.TrimSpace(strings.TrimPrefix(text, "/events"))))
	case strings.HasPrefix(text, "/timezone "):
		return h.handleCommandError(ctx, settings, nil, text, h.changeTimezone(ctx, msg, settings, strings.TrimSpace(strings.TrimPrefix(text, "/timezone "))))
	default:
		// In a 1:1 chat, free-form text with no more specific meaning is most
		// useful as a shortcut back to the personal dashboard instead of the
		// old "groups only" dead end.
		return h.privateStatsMenu(ctx, sendTarget(chatID, nil), userID, locale)
	}
}
