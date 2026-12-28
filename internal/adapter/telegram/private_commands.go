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

	text, addressed := h.addressedText(*msg.Text)
	if !addressed {
		return nil
	}
	chatID := common.ChatID{Value: msg.Chat.ID}
	userID := common.UserID{Value: msg.From.ID}
	locale := h.resolveUserLocale(ctx, userID, msg.From)
	h.markDMReachable(ctx, userID)

	switch {
	case strings.HasPrefix(text, "/start "):
		return h.startLink(ctx, sendTarget(chatID, nil), userID, locale, text)
	case text == "/start", text == "/menu":
		return h.startLanding(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/records":
		return h.seasonScreen(ctx, sendTarget(chatID, nil), userID, locale, "season:records")
	case text == "/teams" || strings.HasPrefix(text, "/teams "):
		return h.favoritesScreen(ctx, sendTarget(chatID, nil), userID, locale, "fav:start", strings.TrimSpace(strings.TrimPrefix(text, "/teams")))
	case text == "/league":
		return h.seasonScreen(ctx, sendTarget(chatID, nil), userID, locale, "season:month")
	case text == "/weekly":
		return h.seasonScreen(ctx, sendTarget(chatID, nil), userID, locale, "season:week")
	case text == "/duels":
		return h.duelScreen(ctx, sendTarget(chatID, nil), userID, locale, "duel:home")
	case text == "/today":
		return h.openPlayerDay(ctx, sendTarget(chatID, nil), userID, locale, common.ChatID{}, 0, false)
	case text == "/stats":
		return h.privateResultsMenu(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/admin":
		return h.adminHub(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/idea":
		return h.suggestionMenu(ctx, sendTarget(chatID, nil), locale)
	case text == "/settings":
		return h.privateSettingsMenu(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/bets":
		return h.renderPersonalBets(ctx, sendTarget(chatID, nil), userID, locale, "", nil, "", 0)
	case strings.HasPrefix(text, "/team_match_admin"):
		return h.handleCommandError(ctx, chat.Settings{ChatID: chatID, Locale: locale}, nil,
			h.handleTeamMatchAdminCommand(ctx, chatID, userID, locale, strings.TrimSpace(strings.TrimPrefix(text, "/team_match_admin"))))
	case strings.HasPrefix(text, "/team_matches"):
		return h.teamMatchQueueMenu(ctx, sendTarget(chatID, nil), userID, locale, 0)
	case text == "/paysupport":
		return h.sendText(ctx, chatID, h.Texts.Get("donation.support", locale), nil)
	case text == "/match_diagnostics", strings.HasPrefix(text, "/match_diagnostics "):
		return h.matchDiagnostics(ctx, sendTarget(chatID, nil), userID, locale, strings.TrimSpace(strings.TrimPrefix(text, "/match_diagnostics")))
	case strings.HasPrefix(text, "/provider_status"):
		return h.providerStatusView(ctx, sendTarget(chatID, nil), userID, locale)
	case text == "/help":
		return h.helpView(ctx, sendTarget(chatID, nil), locale, "d:home", true)
	case !strings.HasPrefix(text, "/") && h.isSuggestion(msg, locale):
		// Same reasoning as the rename reply below: user-scoped, so it
		// must work in every DM rather than only with a managed-chat
		// session open.
		return h.handleCommandError(ctx, chat.Settings{ChatID: chatID, Locale: locale}, nil,
			h.applySuggestionReply(ctx, msg, msg.From, locale, text))
	case !strings.HasPrefix(text, "/") && isRenameReply(msg, locale, h.Texts):
		// User-scoped, not chat-scoped — unlike the events-search reply
		// below, this must work for every DM, not only someone with an
		// active managed-chat session, so it's checked before that gate.
		return h.handleCommandError(ctx, chat.Settings{ChatID: chatID, Locale: locale}, nil, h.applyNicknameReply(ctx, msg, userID, locale, text))
	}

	// Everything below operates on the chat the user's DM session
	// (chat.Repository.DMSession) currently points at: the DM side of the
	// group command surface handed off here by tryRedirectToDMAdmin
	// (/events, /timezone), plus the "reply with a tournament name"
	// continuation of the tour:search button (see requestEventSearch).
	// No active session falls through to the personal dashboard, same as
	// any other free text.
	settings, ok, err := h.currentManagedChat(ctx, userID)
	if err == nil && !ok {
		return h.privateStatsMenu(ctx, sendTarget(chatID, nil), userID, locale)
	}
	if err == nil {
		err = h.managedCommand(ctx, msg, settings, userID, locale, text)
	}
	// The managed group is never the recipient of a private command error.
	if p := surfaceFrom(ctx); p != nil && p.menu != nil {
		markMenuFailure(ctx, err)
		return err
	}
	return h.handleCommandError(ctx, chat.Settings{ChatID: chatID, Locale: locale}, nil, err)
}

func (h *UpdateHandler) managedCommand(ctx context.Context, msg *Message, settings chat.Settings, userID common.UserID, locale common.LocaleCode, text string) error {
	switch {
	case !strings.HasPrefix(text, "/") && isEventSearchReply(msg, settings.Locale, h.Texts):
		return h.searchEvents(ctx, msg, settings, text)
	case !strings.HasPrefix(text, "/") && isTargetSearchReply(msg, settings.Locale, h.Texts):
		return h.searchTargets(ctx, msg, settings, text)
	case !strings.HasPrefix(text, "/") && isPlayerSearchReply(msg, settings.Locale, h.Texts):
		return h.searchPlayers(ctx, msg, settings, text)
	case strings.HasPrefix(text, "/events"):
		return h.searchEvents(ctx, msg, settings, strings.TrimSpace(strings.TrimPrefix(text, "/events")))
	case strings.HasPrefix(text, "/timezone "):
		return h.changeTimezone(ctx, msg, settings, strings.TrimSpace(strings.TrimPrefix(text, "/timezone ")))
	default:
		return h.privateStatsMenu(ctx, sendTarget(common.ChatID{Value: msg.Chat.ID}, nil), userID, locale)
	}
}

// Record only known link families. Never pass a start payload to analytics.
func (h *UpdateHandler) startLink(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, text string) (err error) {
	payload := strings.TrimSpace(strings.TrimPrefix(text, "/start "))
	family, token, _ := strings.Cut(payload, "_")
	section, ok := linkSections[family]
	if !ok {
		return h.startLanding(ctx, target, user, locale)
	}
	if p := surfaceFrom(ctx); p == nil || p.menu == nil {
		var n *common.Navigation
		ctx, n = common.ObserveNavigation(ctx)
		defer func() { h.recordNavigation(n, "link", section, err) }()
	}
	if family == "duel" && token != "" {
		return h.duelScreen(ctx, target, user, locale, "duel:view:"+token)
	}
	switch family {
	case "guide", "games", "events", "setup":
		if id, valid := parseGroupLink(text, family+"_"); valid {
			return h.openGroupStep(ctx, target, user, locale, id, family)
		}
	}
	if id, valid := parseAdminDeepLink(text); valid {
		return h.openManagedChat(ctx, target, user, locale, id)
	}
	if id, valid := parseGroupLink(text, "profile_"); valid {
		return h.dashboardProfile(ctx, target, user, locale, id)
	}
	if id, valid := parseGroupLink(text, playerDeepLinkPrefix); valid {
		return h.openPlayerDay(ctx, target, user, locale, id, 0, false)
	}
	if id, valid := parseStatsDeepLink(text); valid {
		return h.openGroupStatsInDM(ctx, target, user, locale, id)
	}
	if family == "eb" {
		return h.openEventDetail(ctx, target, user, locale, payload)
	}
	if id, event, valid := parsePersonalStatsDeepLink(text); valid {
		return h.openPersonalEventStats(ctx, target, user, locale, id, event)
	}
	if invite, valid := parseInvitationDeepLink(text); valid {
		return h.openInvitationAccept(ctx, target, user, locale, invite)
	}
	common.InvalidateNavigation(ctx)
	return h.personalMenuNotice(ctx, target, locale, h.Texts.Get("callback.link_expired", locale))
}

var linkSections = map[string]string{
	"guide": "help", "games": "manage", "events": "manage", "setup": "survey",
	"profile": "pstats", "duel": "duel", "admin": "manage", "player": "me:day",
	"eb": "stats", "stats": "stats", "pstats": "me:results", "invite": "invite",
}
