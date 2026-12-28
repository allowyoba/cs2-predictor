package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// Callback routing: which button was tapped, whose it was, and which
// chat's settings the screen behind it should be rendered against. The
// screens themselves live in screens_*.go and subscription_flow.go —
// everything here is dispatch, so a new screen is a new case plus a new
// function in the file that owns its area.

func (h *UpdateHandler) handleCallback(ctx context.Context, cb *CallbackQuery) error {
	if cb.Message == nil {
		return h.answer(ctx, cb.ID)
	}
	if cb.Message.Chat.Type == "private" {
		return h.handlePrivateCallback(ctx, cb)
	}
	data := ""
	if cb.Data != nil {
		data = *cb.Data
	}
	scope, data := splitCallbackScope(data)
	settings, err := h.Chats.Find(ctx, common.ChatID{Value: cb.Message.Chat.ID})
	if err != nil {
		h.recordNavigation(nil, "group", data, err)
		return h.callbackFeedback(ctx, cb.ID, h.userLocale(ctx, common.UserID{Value: cb.From.ID}), err)
	}
	if settings == nil || !settings.Active {
		h.recordNavigation(nil, "group", data, chat.ErrAccessDenied)
		return h.alert(ctx, cb.ID, h.Texts.Get("callback.group_unavailable", h.userLocale(ctx, common.UserID{Value: cb.From.ID})))
	}

	// A group menu belongs to whoever opened it: anyone else tapping it gets
	// a private alert instead, and the menu they were looking at is left
	// exactly as its owner left it.
	actor := common.UserID{Value: cb.From.ID}
	if scope.origin != 0 || scope.chatID != nil || (scope.userID != nil && *scope.userID != actor) {
		h.recordNavigation(nil, "group", data, chat.ErrAccessDenied)
		return h.alert(ctx, cb.ID, h.Texts.Get("menu.not_yours", settings.Locale))
	}
	if privateAdminRoute(data) {
		return h.alert(ctx, cb.ID, h.Texts.Get("dashboard.private_admin", settings.Locale))
	}
	return h.groupCallback(withCallbackScope(ctx, scope), cb, *settings, data)
}

func privateAdminRoute(data string) bool {
	return strings.HasPrefix(data, "ops:") || strings.HasPrefix(data, "cfg:") || strings.HasPrefix(data, "ask:") || strings.HasPrefix(data, "admin:") || strings.HasPrefix(data, "access:")
}

func (h *UpdateHandler) groupCallback(ctx context.Context, cb *CallbackQuery, settings chat.Settings, data string) error {
	if cb.Message.EphemeralMessageID != nil || strings.HasPrefix(data, "stats:notif:") || strings.HasPrefix(data, "odds:play:") || strings.HasPrefix(data, "odds:vote:") {
		ctx = context.WithValue(ctx, presentationKey{}, &presentation{chatID: cb.Message.Chat.ID, userID: cb.From.ID, callbackID: cb.ID, ephemeralID: cb.Message.EphemeralMessageID, keepOriginal: strings.HasPrefix(data, "stats:notif:")})
	}
	if cb.Message.Poll == nil {
		h.touchMenu(ctx, settings.ChatID, cb.Message.MessageID)
	}

	ctx, observation := common.ObserveNavigation(ctx)
	answered, cbErr := h.routeCallback(ctx, cb, settings, data)
	h.recordNavigation(observation, "group", data, cbErr)
	if answered {
		return cbErr
	}
	if cbErr != nil {
		return h.callbackFeedback(ctx, cb.ID, settings.Locale, cbErr)
	}
	if err := h.answer(ctx, cb.ID); err != nil {
		loggerFrom(ctx, h.Log).Warn("answerCallbackQuery failed", "error", err)
	}
	return nil
}

func privateManagementAction(data string) bool {
	return strings.HasPrefix(data, "access:") || strings.HasPrefix(data, "mf:") || strings.HasPrefix(data, "fl:") || strings.HasPrefix(data, "bulk:") || strings.HasPrefix(data, "tour:cleanup")
}

// routeCallback dispatches button data and reports whether the handler already answered
// with a toast, avoiding a second answer.
//
// Menu navigation edits the tapped panel in place. stats:notif: buttons send a new
// message so opening standings doesn't overwrite a historical match result.
//
// The route table lives in callback_routes.go.
func (h *UpdateHandler) routeCallback(ctx context.Context, cb *CallbackQuery, settings chat.Settings, data string) (answered bool, err error) {
	ctx = context.WithValue(ctx, settingsCategoryKey{}, settingsCategoryForCallback(data))
	target := editTargetFromCallback(cb, settings.ChatID)
	if privateManagementAction(data) && (cb.Message == nil || cb.Message.Chat.Type != "private" || cb.Message.Chat.ID != cb.From.ID) {
		return false, chat.ErrAccessDenied
	}
	actor := common.UserID{Value: cb.From.ID}
	for _, route := range callbackRoutes {
		if !route.match(data) {
			continue
		}
		if route.guard != nil {
			if guardErr := route.guard(h, ctx, settings.ChatID, actor); guardErr != nil {
				return false, guardErr
			}
		}
		return route.handle(h, ctx, cb, target, settings, data)
	}
	return true, h.expiredButton(ctx, cb.ID, settings.Locale)
}

func (h *UpdateHandler) personalScoring() (scoring.PersonalRepository, error) {
	personal, ok := h.Scoring.(scoring.PersonalRepository)
	if !ok {
		return nil, fmt.Errorf("scoring repository does not support personal statistics")
	}
	return personal, nil
}

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func (h *UpdateHandler) handlePrivateCallback(ctx context.Context, cb *CallbackQuery) error {
	data := ""
	if cb.Data != nil {
		data = *cb.Data
	}
	userID := common.UserID{Value: cb.From.ID}
	if surfaceFrom(ctx) == nil {
		ctx = h.Authorization.WithMenuMembership(ctx, userID)
	}
	var locale common.LocaleCode
	if p := surfaceFrom(ctx); p != nil && p.menu != nil && p.locale != "" {
		locale = p.locale
	} else {
		locale = h.userLocale(ctx, userID)
	}
	target := editTargetFromCallback(cb, common.ChatID{Value: cb.Message.Chat.ID})

	// A chat-scoped button names the chat it acts on, so panels for several
	// different chats can sit in this DM at once and each keeps working —
	// including after the user has opened another one. Keyboards rendered
	// from here inherit the same scope (see scopeKeyboard), so the whole
	// panel stays bound to its chat as the user navigates it.
	scope, data := splitCallbackScope(data)
	// Explicit Mini App actions also need a group stamp on their child buttons.
	if p := surfaceFrom(ctx); p != nil && p.menu != nil && p.managedChat != nil && scope == (callbackScope{}) {
		scope = chatScope(*p.managedChat)
	}
	ctx = withCallbackScope(ctx, scope)
	h.markDMReachable(ctx, userID)
	var observation *common.Navigation
	if p := surfaceFrom(ctx); p == nil || p.menu == nil {
		ctx, observation = common.ObserveNavigation(ctx)
	}

	var err error
	var answered bool
	switch {

	case strings.HasPrefix(data, "lines:"):
		err = h.personalOddsContests(ctx, target, userID, locale, strings.TrimPrefix(data, "lines:"))
	case strings.HasPrefix(data, "pstats:reminder:"):
		page := "me:day:" + strings.TrimPrefix(data, "pstats:reminder:") + ":0"
		err = h.playerCallback(ctx, sendTarget(target.chatID, nil), userID, locale, page)
	case strings.HasPrefix(data, "fav:"):
		err = h.favoritesScreen(ctx, target, userID, locale, data, "")
	case strings.HasPrefix(data, "cup:"):
		err = h.seasonScreen(ctx, target, userID, locale, data)
	case isDuelRoute(data):
		err = h.duelScreen(ctx, target, userID, locale, data)
	case strings.HasPrefix(data, "me:day:"):
		err = h.playerCallback(ctx, target, userID, locale, data)
	case strings.HasPrefix(data, "d:"):
		err = h.dashboardAction(withCallbackScope(ctx, callbackScope{}), target, userID, locale, data)
	case data == "admin:return":
		err = h.adminLanding(ctx, target, userID, locale, true)
	case data == "admin:open":
		err = h.adminHub(ctx, target, userID, locale)
	case data == "admin:open:groups":
		err = h.managedChatsMenu(ctx, target, userID, locale, "admin:open")
	case data == "ops:home":
		err = h.systemToolsMenu(ctx, target, userID, locale)
	case data == "ops:provider_status":
		err = h.providerStatusView(ctx, target, userID, locale)
	case data == "ops:delivery":
		err = h.deliveryView(ctx, target, userID, locale)
	case strings.HasPrefix(data, "ops:delivery:"):
		err = h.deliveryIssues(ctx, target, userID, locale, strings.TrimPrefix(data, "ops:delivery:"))
	case data == "ops:activity":
		err = h.activityView(ctx, target, userID, locale)
	case data == "ops:host_status":
		err = h.hostStatusView(ctx, target, userID, locale)
	case data == "ops:outbox" || data == "hub:outbox":
		err = h.outboxStatusView(ctx, target, userID, locale)
	case data == "ops:outbox:confirm":
		err = h.confirmOutboxReplay(ctx, target, userID, locale)
	case strings.HasPrefix(data, "ops:retry:"):
		err = h.replayDeadLetters(ctx, cb, target, userID, locale, strings.TrimPrefix(data, "ops:retry:"))
	// Alerts are configured for the chat they arrive in, which is the same
	// chat id the deployment lists as an operator contact.
	case data == "ops:alerts":
		if !h.isRootTeamMatchOperator(userID) {
			err = h.refuse(ctx, target, locale, "ops:home")
			break
		}
		err = h.alertsMenu(ctx, target, common.ChatID{Value: cb.Message.Chat.ID}, locale)
	case strings.HasPrefix(data, "ops:alert:"):
		if !h.isRootTeamMatchOperator(userID) {
			err = h.refuse(ctx, target, locale, "ops:home")
			break
		}
		err = h.setAlert(ctx, target, common.ChatID{Value: cb.Message.Chat.ID}, locale,
			strings.TrimPrefix(data, "ops:alert:"))
	case data == "ops:team_match_operators":
		err = h.listTeamMatchOperators(ctx, target, userID, locale)
	case data == "tmatch_admin:add":
		err = h.teamMatchAdminAddMenu(ctx, target, userID, locale)
	case strings.HasPrefix(data, "tmatch_admin:chat:"):
		id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "tmatch_admin:chat:"), 36, 64)
		if parseErr != nil {
			err = newValidationError("invalid team match admin chat id")
		} else {
			err = h.teamMatchAdminPickUserMenu(ctx, target, userID, locale, common.ChatID{Value: id})
		}
	case strings.HasPrefix(data, "tmatch_admin:appoint:"):
		parts := strings.Split(strings.TrimPrefix(data, "tmatch_admin:appoint:"), ":")
		if len(parts) != 2 {
			err = newValidationError("invalid team match admin appoint callback")
			break
		}
		appointeeID, parseErr := strconv.ParseInt(parts[1], 36, 64)
		if parseErr != nil {
			err = newValidationError("invalid team match admin appointee id")
			break
		}
		err = h.appointTeamMatchOperator(ctx, target, userID, locale, common.UserID{Value: appointeeID})
	case strings.HasPrefix(data, "tmatch_admin:remove:"):
		id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "tmatch_admin:remove:"), 36, 64)
		if parseErr != nil {
			err = newValidationError("invalid team match admin operator id")
		} else {
			err = h.removeTeamMatchOperator(ctx, target, userID, locale, common.UserID{Value: id})
		}
	case data == "me:here" && scope.origin < 0:
		err = h.profileGroupResults(ctx, target, userID, locale, common.ChatID{Value: scope.origin})
	case data == "me:results":
		err = h.privateResultsMenu(ctx, target, userID, locale)
	case data == "me:all":
		err = h.renderPrivateStats(ctx, target, userID, locale, scoring.AllTime(), "me:results")
	case data == "me:years":
		err = h.privateYearMenu(ctx, target, userID, locale)
	case strings.HasPrefix(data, "me:months:"):
		year, parseErr := strconv.Atoi(strings.TrimPrefix(data, "me:months:"))
		if parseErr != nil {
			err = newValidationError("invalid personal stats year")
		} else {
			err = h.privateMonthMenu(ctx, target, userID, locale, year)
		}
	case strings.HasPrefix(data, "me:year:") || strings.HasPrefix(data, "me:recentyear:"):
		year, parseErr := strconv.Atoi(strings.SplitN(data, ":", 3)[2])
		if parseErr != nil {
			err = newValidationError("invalid personal stats year")
		} else {
			err = h.renderPrivateStats(ctx, target, userID, locale, scoring.ForYear(year), ternary(strings.HasPrefix(data, "me:recentyear:"), "me:results", "me:years"))
		}
	case strings.HasPrefix(data, "me:month:") || strings.HasPrefix(data, "me:recentmonth:"):
		ym := strings.SplitN(data, ":", 3)[2]
		year, month, parseErr := parseYearMonth(ym)
		if parseErr != nil {
			err = newValidationError("invalid personal stats month")
		} else {
			err = h.renderPrivateStats(ctx, target, userID, locale, scoring.ForMonth(year, month), ternary(strings.HasPrefix(data, "me:recentmonth:"), "me:results", "me:months:"+strconv.Itoa(year)))
		}
	case strings.HasPrefix(data, "me:chats:"):
		page, parseErr := strconv.Atoi(strings.TrimPrefix(data, "me:chats:"))
		if parseErr != nil || page < 0 {
			err = newValidationError("invalid personal chats page")
		} else {
			err = h.privateChatsMenu(ctx, target, userID, locale, page)
		}
	case strings.HasPrefix(data, "me:chat:"):
		parts := strings.Split(data, ":")
		if len(parts) != 4 {
			err = newValidationError("invalid personal chat callback")
			break
		}
		chatID, parseErr := strconv.ParseInt(parts[2], 10, 64)
		if parseErr != nil {
			err = newValidationError("invalid personal chat id")
			break
		}
		page, parseErr := strconv.Atoi(parts[3])
		if parseErr != nil || page < 0 {
			err = newValidationError("invalid personal chats page")
			break
		}
		err = h.renderPrivateChatStats(ctx, target, userID, common.ChatID{Value: chatID}, locale, page)
	case strings.HasPrefix(data, "me:bets:c:"):
		parts := strings.Split(data, ":")
		if len(parts) != 6 {
			err = newValidationError("invalid personal bets callback")
			break
		}
		chatID, parseErr := strconv.ParseInt(parts[3], 10, 64)
		if parseErr != nil {
			err = newValidationError("invalid personal bets chat id")
			break
		}
		listPage, parseErr := strconv.Atoi(parts[4])
		if parseErr != nil || listPage < 0 {
			err = newValidationError("invalid personal bets list page")
			break
		}
		page, parseErr := strconv.Atoi(parts[5])
		if parseErr != nil || page < 0 {
			err = newValidationError("invalid personal bets page")
			break
		}
		cid := common.ChatID{Value: chatID}
		err = h.privateBetsMenu(ctx, target, userID, locale, cid, page, listPage)
	case strings.HasPrefix(data, "me:bets:f:"):
		game, chatID, kind, page, parseErr := parseBetsFilterCallback(strings.TrimPrefix(data, "me:bets:f:"))
		if parseErr != nil {
			err = newValidationError("invalid personal bets filter")
		} else {
			err = h.renderPersonalBets(ctx, target, userID, locale, game, chatID, kind, page)
		}
	case data == "me:locale:ru" || data == "me:locale:en":
		next := common.LocaleRU
		if data == "me:locale:en" {
			next = common.LocaleEN
		}
		if next == locale {
			err = h.privateSettingsMenu(ctx, target, userID, locale)
			break
		}
		if setErr := h.Chats.SetUserLocale(ctx, userID, next); setErr != nil {
			err = setErr
			break
		}
		err = h.privateSettingsMenu(ctx, target, userID, next)
	case data == "ops:access":
		err = h.miniAppAccessQueue(ctx, target, userID, locale, "")
	case strings.HasPrefix(data, adminAccessPagePrefix):
		err = h.miniAppAccessQueue(ctx, target, userID, locale, strings.TrimPrefix(data, adminAccessPagePrefix))
	case strings.HasPrefix(data, "ops:access:view:"):
		err = h.miniAppAccessRequest(ctx, target, userID, locale, strings.TrimPrefix(data, "ops:access:view:"))
	case strings.HasPrefix(data, "ops:access:grant:"):
		err = h.decideMiniAppAccessFromQueue(ctx, cb, target, userID, locale, strings.TrimPrefix(data, "ops:access:grant:"), chat.MiniAppGranted)
	case strings.HasPrefix(data, "ops:access:deny:"):
		err = h.decideMiniAppAccessFromQueue(ctx, cb, target, userID, locale, strings.TrimPrefix(data, "ops:access:deny:"), chat.MiniAppDenied)
	case strings.HasPrefix(data, "ops:review:") || strings.HasPrefix(data, "ops:apply:"):
		err = h.systemSettingAction(ctx, target, userID, locale, data)
	case data == "prefs:home":
		err = h.notificationsMenu(ctx, target, userID, locale)
	case strings.HasPrefix(data, "prefs:set:"):
		err = h.setNotification(ctx, target, userID, locale, strings.TrimPrefix(data, "prefs:set:"))
	case data == "me:achievements":
		err = h.achievementsView(ctx, target, userID, locale)
	case data == "me:insights":
		err = h.renderPersonalInsights(ctx, target, userID, locale, "", nil)
	case strings.HasPrefix(data, "me:insights:"):
		game, chatID, parseErr := parseInsightsCallback(strings.TrimPrefix(data, "me:insights:"))
		if parseErr != nil {
			err = newValidationError("invalid insights filter")
		} else {
			err = h.renderPersonalInsights(ctx, target, userID, locale, game, chatID)
		}
	case data == "me:rules:settings" || data == "me:rules:home":
		back := ternary(data == "me:rules:settings", "me:help", "me:help:home")
		err = h.rulesView(ctx, target, chat.Settings{ChatID: target.chatID, Locale: locale}, back)
	case data == "me:help:home":
		err = h.helpView(ctx, target, locale, "d:home", true)
	case data == "me:help":
		err = h.helpView(ctx, target, locale, "d:settings", true)
	case data == "me:rename":
		err = h.renameMenu(ctx, target, userID, locale)
	case data == "me:timezone":
		err = h.userTimezoneView(ctx, target, userID, locale)
	case strings.HasPrefix(data, "me:tz:"):
		err = h.setUserTimezone(ctx, cb, target, userID, locale, strings.TrimPrefix(data, "me:tz:"))
	case data == "miniapp:request":
		err = h.requestMiniAppAccess(ctx, cb, target, userID, locale)
	case data == "miniapp:pending":
		err = h.toast(ctx, cb.ID, h.Texts.Get("miniapp.pending", locale))
	case strings.HasPrefix(data, "miniapp:grant:"):
		err = h.decideMiniAppAccess(ctx, cb, userID, locale, strings.TrimPrefix(data, "miniapp:grant:"), chat.MiniAppGranted)
	case strings.HasPrefix(data, "miniapp:deny:"):
		err = h.decideMiniAppAccess(ctx, cb, userID, locale, strings.TrimPrefix(data, "miniapp:deny:"), chat.MiniAppDenied)
	case data == "idea:menu":
		err = h.suggestionMenu(ctx, target, locale)
	case data == "idea:write":
		err = h.requestSuggestion(ctx, common.ChatID{Value: cb.Message.Chat.ID}, locale)
	case data == cbRenameAsk():
		err = h.requestNickname(ctx, common.ChatID{Value: cb.Message.Chat.ID}, locale)
	case data == cbRenameReset():
		if resetErr := h.Chats.SetNickname(ctx, userID, ""); resetErr != nil {
			err = resetErr
			break
		}
		if toastErr := h.toast(ctx, cb.ID, "✅ "+h.Texts.Get("dm.rename_was_reset", locale)); toastErr != nil {
			err = toastErr
			break
		}
		answered = true
		err = h.renameMenu(ctx, target, userID, locale)
	case strings.HasPrefix(data, "tmatch:ans:"):
		err = h.answerTeamMatchAsk(ctx, target, userID, locale, strings.TrimPrefix(data, "tmatch:ans:"))
	case data == "tmatch:continue:yes":
		err = h.setTeamMatchHelperOptOut(ctx, target, userID, locale, false)
	case data == "tmatch:continue:no":
		err = h.setTeamMatchHelperOptOut(ctx, target, userID, locale, true)
	case strings.HasPrefix(data, "team_matches:list:"):
		page, parseErr := strconv.Atoi(strings.TrimPrefix(data, "team_matches:list:"))
		if parseErr != nil || page < 0 {
			err = newValidationError("invalid team match page")
		} else {
			err = h.teamMatchQueueMenu(ctx, target, userID, locale, page)
		}
	case strings.HasPrefix(data, "team_matches:open:"):
		reqID, parseErr := common.ParseRequestID(strings.TrimPrefix(data, "team_matches:open:"))
		if parseErr != nil {
			err = newValidationError("invalid team match request id")
		} else {
			err = h.teamMatchCardMenu(ctx, target, userID, locale, reqID)
		}
	case strings.HasPrefix(data, "team_matches:pick:"):
		parts := strings.Split(strings.TrimPrefix(data, "team_matches:pick:"), ":")
		reqID, parseErr := common.ParseRequestID(parts[0])
		index, indexErr := -1, error(nil)
		if len(parts) == 2 {
			index, indexErr = strconv.Atoi(parts[1])
		}
		if len(parts) != 2 || parseErr != nil || indexErr != nil {
			err = newValidationError("invalid team match pick")
			break
		}
		if confirmErr := h.confirmTeamMatch(ctx, userID, reqID, index); confirmErr != nil {
			if errors.Is(confirmErr, errTeamMatchAlreadyResolved) {
				common.InvalidateNavigation(ctx)
				err = h.alert(ctx, cb.ID, h.Texts.Get("teammatch.ask_expired", locale))
				answered = true
				break
			}
			err = confirmErr
			break
		}
		err = h.teamMatchQueueMenu(ctx, target, userID, locale, 0)
	case strings.HasPrefix(data, "team_matches:reject:"):
		reqID, parseErr := common.ParseRequestID(strings.TrimPrefix(data, "team_matches:reject:"))
		if parseErr != nil {
			err = newValidationError("invalid team match request id")
			break
		}
		if rejectErr := h.rejectTeamMatch(ctx, userID, reqID); rejectErr != nil {
			if errors.Is(rejectErr, errTeamMatchAlreadyResolved) {
				common.InvalidateNavigation(ctx)
				err = h.alert(ctx, cb.ID, h.Texts.Get("teammatch.ask_expired", locale))
				answered = true
				break
			}
			err = rejectErr
			break
		}
		err = h.teamMatchQueueMenu(ctx, target, userID, locale, 0)
	case strings.HasPrefix(data, "admin:group:"):
		id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "admin:group:"), 36, 64)
		if parseErr != nil || id >= 0 {
			err = newValidationError("invalid managed chat id")
		} else {
			err = h.openManagedChat(ctx, target, userID, locale, common.ChatID{Value: id})
		}
	case strings.HasPrefix(data, "unsubok:"):
		// Handled directly rather than via tryDelegateToManagedChat: the
		// tapping user might be a different manager entirely, fanned out a
		// confirmation request for a chat their OWN DM session (if any)
		// isn't even pointed at — see confirmUnsubscribe's doc comment.
		answered, err = h.confirmUnsubscribe(ctx, cb, strings.TrimPrefix(data, "unsubok:"))
	case strings.HasPrefix(data, "unsubreject:"):
		answered, err = h.rejectUnsubscribe(ctx, cb, strings.TrimPrefix(data, "unsubreject:"))
	case strings.HasPrefix(data, "invite:accept:"):
		err = h.acceptInvitation(ctx, cb, target, userID, locale, strings.TrimPrefix(data, "invite:accept:"))
	case strings.HasPrefix(data, "invite:decline:"):
		err = h.respond(ctx, target, h.Texts.Get("invite.declined", locale), nil)
	default:
		delegated, delegatedAnswered, delegateErr := h.tryDelegateToManagedChat(ctx, cb, userID, data, locale)
		switch {
		case !delegatedAnswered && scope.chatID != nil && errors.Is(delegateErr, chat.ErrAccessDenied):
			common.DenyNavigation(ctx)
			err = h.personalMenuNotice(ctx, target, locale, h.Texts.Get("error.forbidden", locale))
		case delegated || delegateErr != nil:
			answered, err = delegatedAnswered, delegateErr
		case scope.chatID != nil:
			err = h.unavailableGroup(ctx, target, locale)
		default:
			common.InvalidateNavigation(ctx)
			answered = true
			err = h.toast(ctx, cb.ID, h.Texts.Get("dashboard.expired", locale))
		}
	}

	if observation != nil {
		h.recordNavigation(observation, "private", data, err)
	} else {
		markMenuFailure(ctx, err)
	}
	finalErr := h.handleCommandError(ctx, chat.Settings{ChatID: common.ChatID{Value: cb.Message.Chat.ID}, Locale: locale}, nil, err)
	if answered {
		return finalErr
	}
	if answerErr := h.answer(ctx, cb.ID); answerErr != nil && finalErr == nil {
		loggerFrom(ctx, h.Log).Warn("answerCallbackQuery failed", "error", answerErr)
	}
	return finalErr
}

// tryDelegateToManagedChat resolves the DM's managed-chat session and passes its
// callback to the shared group route table.
//
// Mutating routes recheck manager rights against the managed chat using the tapping
// user's ID. With no session, return delegated=false so normal DM handling continues.
func (h *UpdateHandler) tryDelegateToManagedChat(ctx context.Context, cb *CallbackQuery, userID common.UserID, data string, locale common.LocaleCode) (delegated, answered bool, err error) {
	settings, ok, err := h.targetManagedChat(ctx, userID)
	if err != nil || !ok {
		return false, false, err
	}
	if strings.HasPrefix(data, "g:") || strings.HasPrefix(data, "rank:") || strings.HasPrefix(data, "tour:v:") || strings.HasPrefix(data, "tour:read") {
		settings.Locale = locale
	}
	answered, err = h.routeCallback(ctx, cb, settings, data)
	return true, answered, err
}

// targetManagedChat resolves which chat a DM action applies to, preferring
// the chat stamped into the button itself over the user's stored session:
// the stamp is what the panel on screen was rendered for, whereas the
// session is only ever "the last panel opened". Preferring the stamp is
// what makes several chats' panels usable side by side, and it's why an
// older panel scrolled back to still acts on its own chat.
//
// Only successful management checks may move the DM session (recordManaged).
func (h *UpdateHandler) targetManagedChat(ctx context.Context, userID common.UserID) (chat.Settings, bool, error) {
	scope := callbackScopeFrom(ctx)
	if scope.chatID == nil {
		return h.currentManagedChat(ctx, userID)
	}
	p := surfaceFrom(ctx)
	if p != nil && p.menu != nil && p.managedChat != nil && *p.managedChat != *scope.chatID {
		return chat.Settings{}, false, chat.ErrAccessDenied
	}
	settings, err := h.readableGroup(ctx, *scope.chatID, userID)
	if err != nil || settings == nil {
		return chat.Settings{}, false, err
	}
	return *settings, true, nil
}

// currentManagedChat resolves the chat a user's DM session
// (chat.Repository.DMSession) currently points at, if any and still
// present. ok=false covers every "nothing to delegate to" case uniformly
// — no session set, or the session's chat has since vanished — so
// callers don't need to distinguish them.
func (h *UpdateHandler) currentManagedChat(ctx context.Context, userID common.UserID) (chat.Settings, bool, error) {
	var chatID *common.ChatID
	var err error
	if p := surfaceFrom(ctx); p != nil && p.menu != nil {
		chatID = p.managedChat
	} else {
		chatID, err = h.Chats.DMSession(ctx, userID)
	}
	if err != nil {
		return chat.Settings{}, false, err
	}
	if chatID == nil || chatID.Value >= 0 {
		return chat.Settings{}, false, nil
	}
	settings, err := h.Chats.Find(ctx, *chatID)
	if err != nil {
		return chat.Settings{}, false, err
	}
	if settings == nil || !settings.Active {
		return chat.Settings{}, false, nil
	}
	if err := h.requireManager(ctx, *chatID, userID); err != nil {
		return chat.Settings{}, false, err
	}
	return *settings, true, nil
}

func (h *UpdateHandler) answer(ctx context.Context, callbackID string) error {
	_, err := h.Client.Call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": callbackID})
	return err
}
