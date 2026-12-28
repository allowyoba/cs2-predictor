package telegram

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// Keep callback matching, access guards and handlers in one route table. Routes with
// guard:nil are easy to audit for intentional access without a manager check.
//
// Handlers receive the resolved callback, reply target, settings and untrimmed data.

type callbackHandler func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (answered bool, err error)

type callbackGuard func(h *UpdateHandler, ctx context.Context, chatID common.ChatID, userID common.UserID) error

type callbackRoute struct {
	match  func(data string) bool
	guard  callbackGuard
	handle callbackHandler
}

func exact(want string) func(string) bool {
	return func(data string) bool { return data == want }
}

func prefixed(want string) func(string) bool {
	return func(data string) bool { return strings.HasPrefix(data, want) }
}

// --- guards ---
//
// Named wrappers around the three checks routes use, so the table reads as
// "guardManager" / "guardTelegramAdmin" / "guardPermission(X)" instead of a
// differently-indented inline call repeated at ~25 call sites.

func guardGroupMember(h *UpdateHandler, ctx context.Context, id common.ChatID, user common.UserID) error {
	if h.Authorization == nil {
		return chat.ErrAccessDenied
	}
	member, err := h.Authorization.IsMember(ctx, id, user)
	if err != nil {
		return err
	}
	if !member {
		return chat.ErrAccessDenied
	}
	return nil
}

func guardManager(h *UpdateHandler, ctx context.Context, chatID common.ChatID, userID common.UserID) error {
	return h.requireManager(ctx, chatID, userID)
}

func guardTelegramAdmin(h *UpdateHandler, ctx context.Context, chatID common.ChatID, userID common.UserID) error {
	return h.requireTelegramAdmin(ctx, chatID, userID)
}

func guardPermission(permission chat.Permission) callbackGuard {
	return func(h *UpdateHandler, ctx context.Context, chatID common.ChatID, userID common.UserID) error {
		return h.requirePermission(ctx, chatID, userID, permission)
	}
}

// simple adapts a plain "render this screen" renderer — the (ctx, target,
// settings) error shape most screens_*.go functions already have — into the
// full callbackHandler shape, so most simple() call sites below are a bare
// method expression such as simple((*UpdateHandler).statsMenu).
func simple(fn func(h *UpdateHandler, ctx context.Context, target replyTarget, settings chat.Settings) error) callbackHandler {
	return func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, fn(h, ctx, target, settings)
	}
}

// callbackRoutes is checked in order, first match wins — exactly like the
// switch it replaces. Built once at package init rather than per call.
var callbackRoutes = []callbackRoute{
	{match: exact("settings:root"), guard: guardManager, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
		return false, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
	}},
	{match: prefixed("settings:section:"), guard: guardManager, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		if settingsCategoryForCallback(data) == "" {
			return true, h.expiredButton(ctx, cb.ID, settings.Locale)
		}
		return false, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
	}},

	{match: exact("settings:odds"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).oddsSettings)},
	{match: exact("settings:odds:toggle"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
		return h.toggleOdds(ctx, cb, target, settings)
	}},
	{match: func(data string) bool { return previewKind(data) != "" }, guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		if err := h.flipChatNotification(ctx, settings.ChatID, previewKind(data)); err != nil {
			return false, err
		}
		h.logAdminAction(ctx, settings.ChatID, &cb.From, "notify", string(previewKind(data)))
		return false, h.oddsSettings(ctx, target, settings)
	}},
	{match: prefixed("settings:odds:policy:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.changeOddsPolicy(ctx, cb, target, settings, data)
	}},
	{match: exact("odds:contests"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.oddsContests(ctx, cb, target, settings)
	}},
	{match: prefixed("odds:play:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.oddsContest(ctx, cb, target, settings, data)
	}},
	{match: prefixed("odds:vote:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.oddsContest(ctx, cb, target, settings, data)
	}},
	{match: prefixed("stats:ob:"), guard: guardGroupMember, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.oddsPeriodRoute(ctx, target, settings, data)
	}},
	{match: prefixed("stats:odds:"), guard: guardGroupMember, handle: func(h *UpdateHandler, ctx context.Context, _ *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.oddsBoard(ctx, target, settings, data)
	}},
	{match: exact("g:rank"), handle: routeDashboardRanking},
	{match: exact("g:odds"), handle: routeDashboardRanking},
	{match: exact("g:results"), handle: simple((*UpdateHandler).groupResults)},
	{match: exact("g:events"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, _ string) (bool, error) {
		return false, h.subscribedEvents(ctx, target, s, false)
	}},
	{match: exact("g:home"), handle: routeMenuMain},
	{match: exact("g:stats"), handle: simple((*UpdateHandler).statsMenu)},
	{match: exact("menu:events"), handle: simple((*UpdateHandler).eventMenu)},
	{match: exact("menu:targets"), guard: guardPermission(chat.PermissionManageMatches), handle: simple((*UpdateHandler).targetsMenu)},
	{match: exact("targets:search"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.requestTargetSearch(ctx, cb, settings)
	}},
	{match: exact("targets:mine"), guard: guardPermission(chat.PermissionManageMatches), handle: simple((*UpdateHandler).targetsMine)},
	{match: prefixed("targets:sub:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.subscribeTarget(ctx, cb, target, settings, strings.TrimPrefix(data, "targets:sub:"))
	}},
	{match: prefixed("targets:unsub:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.unsubscribeTarget(ctx, cb, target, settings, strings.TrimPrefix(data, "targets:unsub:"))
	}},
	{match: prefixed("targets:browse:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.browseTargets(ctx, target, settings, browseTeams, parseBrowsePage(data, "targets:browse:"))
	}},
	{match: prefixed("targets:pbrowse:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.browseTargets(ctx, target, settings, browsePlayers, parseBrowsePage(data, "targets:pbrowse:"))
	}},
	{match: exact("targets:psearch"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.requestPlayerSearch(ctx, cb, settings)
	}},
	// Before targets:sub:/targets:unsub: would be reached by a prefix test,
	// these two have their own prefixes — "psub"/"punsub" share no prefix
	// with them, so the order here is documentation rather than load-bearing.
	{match: prefixed("targets:psub:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.subscribePlayer(ctx, cb, target, settings, strings.TrimPrefix(data, "targets:psub:"))
	}},
	{match: prefixed("targets:punsub:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.unsubscribePlayer(ctx, cb, target, settings, strings.TrimPrefix(data, "targets:punsub:"))
	}},
	{match: exact("events:add"), guard: guardPermission(chat.PermissionManageEvents), handle: simple((*UpdateHandler).eventAddMenu)},
	{match: prefixed("events:add:"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		_, game := splitGame(data)
		return false, h.eventAddGameMenu(ctx, target, settings, game)
	}},
	{match: prefixed("events:search"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		_, game := splitGame(data)
		scoped, err := eventGameSettings(settings, game)
		if err != nil {
			return false, err
		}
		return false, h.requestEventSearch(ctx, cb, scoped)
	}},
	{match: prefixed("events:browse:"), guard: guardPermission(chat.PermissionManageEvents), handle: routeEventsBrowse},
	{match: func(data string) bool {
		return data == "events:cleanup" || strings.HasPrefix(data, "events:cleanup:page:")
	}, guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.cleanupMenu(ctx, target, settings, parseBrowsePage(data, "events:cleanup:page:"))
	}},
	{match: exact("events:cleanup:go"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.cleanupFinished(ctx, cb, target, settings)
	}},
	{match: func(data string) bool { return data == "events:mine" || strings.HasPrefix(data, "events:mine:") }, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.subscribedEventsPage(ctx, target, settings, cb.Message.Chat.Type == "private", parseBrowsePage(data, "events:mine:"))
	}},
	{match: prefixed("events:view:"), handle: routeEventsView},
	{match: prefixed("major:set:"), guard: guardPermission(chat.PermissionManageEvents), handle: routeMajorFinalSetting},
	{match: prefixed("major:full:"), guard: guardPermission(chat.PermissionManageEvents), handle: routeMajorFinalFormat},
	{match: prefixed("major:diag:"), guard: guardPermission(chat.PermissionViewStats), handle: routeMajorFinalDiagnostics},
	{match: prefixed("major:board:"), handle: routeMajorFinalBoard},
	// Every active manager can see the access section. Each write checks its own permission.
	{match: exact("menu:settings"), guard: guardManager, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
	}},
	{match: prefixed(pollSchedulePrefix), guard: guardGroupMember, handle: routePollSchedule},
	{match: exact("schedule:refresh"), guard: guardGroupMember, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, _ replyTarget, settings chat.Settings, _ string) (bool, error) {
		return h.refreshSchedule(ctx, cb, settings)
	}},
	{match: exact("g:matches"), handle: simple((*UpdateHandler).upcoming)},
	{match: prefixed("g:matches:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		game := parseGameToken(strings.TrimPrefix(data, "g:matches:"))
		if game == "" || !settings.GameEnabled(game) {
			return false, h.upcoming(ctx, target, settings)
		}
		return false, h.upcomingMatches(ctx, target, settings, game)
	}},
	{match: prefixed("sr:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.rulesView(ctx, target, settings, "stats:p:"+strings.TrimPrefix(data, "sr:"))
	}},
	{match: prefixed("g:rules"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		// The rules are reachable from more than one place now (the menu,
		// and the help screen in either surface), so the screen carries
		// where it came from rather than always returning to the group
		// menu — which, from a private chat, is a menu the reader was
		// never on.
		back := strings.TrimPrefix(strings.TrimPrefix(data, "g:rules"), ":")
		if back == "" {
			back = "g:home"
		}
		return false, h.rulesView(ctx, target, settings, back)
	}},
	{match: exact("menu:help"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.helpView(ctx, target, settings.Locale, "g:home", cb.Message.Chat.Type == "private")
	}},
	{match: prefixed("stats:p:"), handle: routeStatsPage},
	{match: prefixed("stats:f:"), handle: routeStatsPage},
	{match: prefixed("stats:all"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		_, game := splitGame(data)
		return false, h.renderLeaderboard(ctx, target, settings, scoring.AllTime().ForGame(game), "g:stats", common.UserID{Value: cb.From.ID})
	}},
	{match: exact("stats:years"), handle: simple((*UpdateHandler).yearMenu)},
	{match: prefixed("stats:months:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		year, _ := strconv.Atoi(strings.TrimPrefix(data, "stats:months:"))
		return false, h.monthMenu(ctx, target, settings, year)
	}},
	{match: prefixed("stats:year:"), handle: routeStatsYear},
	{match: prefixed("stats:month:"), handle: routeStatsMonth},
	{match: prefixed("stats:event:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		id, err := uuid.Parse(strings.TrimPrefix(data, "stats:event:"))
		if err != nil {
			return false, newValidationError("invalid event id")
		}
		return false, h.renderLeaderboard(ctx, target, settings, scoring.ForEvent(common.EventID{Value: id}), "stats:events", common.UserID{Value: cb.From.ID})
	}},
	{match: prefixed("stats:mine:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		id, err := uuid.Parse(strings.TrimPrefix(data, "stats:mine:"))
		if err != nil {
			return false, newValidationError("invalid event id")
		}
		return false, h.personalStats(ctx, target, settings, cb.From, common.EventID{Value: id})
	}},
	{match: prefixed("stats:notif:event:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		id, err := uuid.Parse(strings.TrimPrefix(data, "stats:notif:event:"))
		if err != nil {
			return false, newValidationError("invalid event id")
		}
		notifTarget := sendTarget(settings.ChatID, cb.Message.MessageThreadID)
		return false, h.renderLeaderboard(ctx, notifTarget, settings, scoring.ForEvent(common.EventID{Value: id}), "stats:events", common.UserID{Value: cb.From.ID})
	}},
	{match: prefixed("stats:notif:mine:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		id, err := uuid.Parse(strings.TrimPrefix(data, "stats:notif:mine:"))
		if err != nil {
			return false, newValidationError("invalid event id")
		}
		notifTarget := sendTarget(settings.ChatID, cb.Message.MessageThreadID)
		return false, h.personalStats(ctx, notifTarget, settings, cb.From, common.EventID{Value: id})
	}},
	{match: exact("stats:events"), handle: simple((*UpdateHandler).eventStatsMenu)},
	{match: prefixed("fy:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.routeFollowYear(ctx, cb, target, settings, data)
	}},
	{match: prefixed("tmode:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.toggleFollowMode(ctx, cb, target, settings, data)
	}},

	{match: exact("stats:teams"), handle: simple((*UpdateHandler).targetStatsMenu)},
	{match: prefixed("stats:target:team:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.targetTeamStats(ctx, target, settings, strings.TrimPrefix(data, "stats:target:team:"), common.UserID{Value: cb.From.ID})
	}},
	{match: prefixed("stats:evbets:me:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		id, err := uuid.Parse(strings.TrimPrefix(data, "stats:evbets:me:"))
		if err != nil {
			return false, newValidationError("invalid event id")
		}
		eventID := common.EventID{Value: id}
		viewer := common.UserID{Value: cb.From.ID}
		return false, h.renderEventBets(ctx, target, settings, eventID, viewer, "", viewer, "stats:event:"+id.String())
	}},
	{match: prefixed("stats:evbets:u:"), handle: routeEventBetsForUser},
	{match: prefixed("stats:evpick:"), handle: routeEventParticipantPicker},
	{match: prefixed("stats:chart:"), handle: routeStatsChart},
	{match: prefixed("stats:rankchart:"), handle: routeStatsRankChart},
	// guardManager (not the stricter guardTelegramAdmin the moderators:*
	// mutation routes below use): seeing who the other moderators are is
	// harmless for an existing moderator to know, but was previously
	// reachable with no check at all — including via a forged/replayed
	// callback_data naming an arbitrary chat this caller doesn't belong to
	// — disclosing that chat's moderator roster (names, usernames, ids).
	{match: exact("settings:moderators"), guard: guardManager, handle: simple((*UpdateHandler).moderatorsView)},
	{match: exact("bulk:menu"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.bulkMenu(ctx, cb, target, settings)
	}},
	{match: prefixed("bulk:ask:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).bulkConfirm},
	{match: prefixed("bulk:do:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).bulkConfirm},
	{match: exact("settings:timezone"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).timezoneView)},
	{match: prefixed("settings:tz:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setTimezone(ctx, cb, target, settings, strings.TrimPrefix(data, "settings:tz:"))
	}},
	{match: exact("settings:history"), guard: guardPermission(chat.PermissionViewStats), handle: simple((*UpdateHandler).historyView)},
	// Appointing/removing a moderator or editing their permissions is
	// Telegram-admin-only (see chat.Permission's doc comment) — a moderator
	// must never be able to manage other moderators.
	{match: exact("moderators:add"), guard: guardTelegramAdmin, handle: simple((*UpdateHandler).assignMenuView)},
	{match: prefixed("moderators:pick:"), guard: guardTelegramAdmin, handle: routeModeratorsPick},
	{match: prefixed("moderators:card:"), guard: guardTelegramAdmin, handle: routeModeratorsCard},
	{match: prefixed("moderators:permstart:"), guard: guardTelegramAdmin, handle: routeModeratorsPermStart},
	{match: prefixed("moderators:permpreset:"), guard: guardTelegramAdmin, handle: routeModeratorsPermPreset},
	{match: prefixed("moderators:permtoggle:"), guard: guardTelegramAdmin, handle: routeModeratorsPermToggle},
	{match: prefixed("moderators:permconfirm:"), guard: guardTelegramAdmin, handle: routeModeratorsPermConfirm},
	{match: prefixed("moderators:permapply:"), guard: guardTelegramAdmin, handle: routeModeratorsPermApply},
	{match: prefixed("moderators:invite:revoke:ask:"), guard: guardTelegramAdmin, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.invitationRevokeAskView(ctx, target, settings, strings.TrimPrefix(data, "moderators:invite:revoke:ask:"))
	}},
	{match: prefixed("moderators:invite:revoke:do:"), guard: guardTelegramAdmin, handle: routeModeratorsInviteRevokeDo},
	{match: prefixed("moderators:remove:ask:"), guard: guardTelegramAdmin, handle: routeModeratorsRemoveAsk},
	{match: prefixed("moderators:remove:do:"), guard: guardTelegramAdmin, handle: routeModeratorsRemoveDo},

	{match: prefixed("setup:"), guard: guardTelegramAdmin, handle: (*UpdateHandler).setupSurvey},
	{match: exact("settings:survey"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).surveyMenu)},
	{match: prefixed("settings:survey:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).surveyQuestion},
	{match: exact("settings:scoring"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).pointsModeView)},
	{match: prefixed("settings:scoring:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setPointsMode(ctx, cb, target, settings, competition.PointsMode(strings.TrimPrefix(data, "settings:scoring:")))
	}},
	{match: prefixed("settings:exact_tiebreak:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setDeliveryOrRankRule},
	{match: prefixed("settings:quiet_silent:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setDeliveryOrRankRule},
	{match: exact("settings:match_updates"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
		return h.toggleMatchUpdates(ctx, cb, target, settings)
	}},
	{match: exact("settings:ai_ranked"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
		return h.toggleAIRanked(ctx, cb, target, settings)
	}},
	{match: exact("settings:result_format"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
		return h.toggleResultFormat(ctx, cb, target, settings)
	}},
	{match: exact("settings:event_table"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: prefixed("settings:event_table:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: exact("settings:notification_mode"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: prefixed("settings:notification_mode:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: exact("settings:result_lists"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).resultListVisibilityView)},
	{match: prefixed("settings:result_lists:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setResultListVisibility(ctx, cb, target, settings, strings.TrimPrefix(data, "settings:result_lists:"))
	}},
	{match: exact("settings:result_size"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).resultSizeView)},
	{match: prefixed("settings:result_size:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setResultSize(ctx, cb, target, settings, strings.TrimPrefix(data, "settings:result_size:"))
	}},
	{match: exact("settings:locale"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsLocale},
	{match: exact("settings:defer_matches"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsDeferMatches},
	{match: exact("settings:top_tier"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsTopTier},
	{match: exact("settings:auto_subscribe"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsAutoSubscribe},
	{match: prefixed("settings:auto_subscribe:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsAutoSubscribeGame},
	{match: exact("settings:quiet"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).quietHoursView)},
	{match: prefixed("settings:quiet:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setQuietHours(ctx, cb, target, settings, strings.TrimPrefix(data, "settings:quiet:"))
	}},
	{match: exact("settings:flags"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsFlags},
	{match: prefixed("settings:year:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.electionView(ctx, target, settings, strings.TrimPrefix(data, "settings:year:"))
	}},
	{match: exact("settings:presets"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.notificationPresets(ctx, target, settings, "", false)
	}},
	{match: prefixed("settings:preset:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.notificationPresets(ctx, target, settings, strings.TrimPrefix(data, "settings:preset:"), false)
	}},
	{match: prefixed("settings:presetapply:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.notificationPresets(ctx, target, settings, strings.TrimPrefix(data, "settings:presetapply:"), true)
	}},
	{match: exact("settings:notify"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsNotify},
	{match: prefixed("settings:pollmedia:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.setPollMedia(ctx, target, settings.ChatID, settings.Locale, strings.TrimPrefix(data, "settings:pollmedia:"))
	}},
	{match: prefixed("settings:notifycat:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.chatPreferenceCategoryMenu(ctx, target, settings.ChatID, settings.Locale, strings.TrimPrefix(data, "settings:notifycat:"))
	}},
	{match: prefixed("settings:notify:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsNotifyToggle},
	{match: exact("settings:stream_language"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsStreamLanguage},
	{match: exact("settings:games"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).gamesView)},
	{match: prefixed("settings:games:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsGamesToggle},
	{match: prefixed("subscribe:"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.subscribe(ctx, cb, target, settings, strings.TrimPrefix(data, "subscribe:"))
	}},
	{match: prefixed(crossSellDismissPrefix), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.dismissCrossSell(ctx, target, settings, trimCrossSellDismiss(data))
	}},
	{match: prefixed("unsubscribe:"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.unsubscribe(ctx, cb, target, settings, strings.TrimPrefix(data, "unsubscribe:"))
	}},
	{match: prefixed("unsubok:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.confirmUnsubscribe(ctx, cb, strings.TrimPrefix(data, "unsubok:"))
	}},
	{match: prefixed("unsubreject:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.rejectUnsubscribe(ctx, cb, strings.TrimPrefix(data, "unsubreject:"))
	}},
	{match: prefixed("event-topic:"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setEventTopic(ctx, cb, settings, strings.TrimPrefix(data, "event-topic:"))
	}},
}

// --- handlers with real parsing/branching, kept as named functions rather
// than inline closures purely for readability (same logic as their former
// case bodies, unchanged) ---

func routeMenuMain(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	if cb.Message.Chat.Type == "private" {
		if accessErr := h.requireManager(ctx, settings.ChatID, common.UserID{Value: cb.From.ID}); accessErr != nil {
			if errors.Is(accessErr, chat.ErrAccessDenied) {
				return false, h.readOnlyGroupMenu(ctx, target, settings)
			}
			return false, accessErr
		}
	}
	return false, h.menu(ctx, target, settings, cb.Message.Chat.Type == "private")
}

func routeEventsBrowse(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	data, game := splitGame(data)
	scoped, err := eventGameSettings(settings, game)
	if err != nil {
		return false, err
	}
	mode, page, err := parseEventBrowseCallback(data)
	if err != nil {
		return false, err
	}
	return false, h.renderEventBrowse(ctx, target, scoped, mode == "top", page)
}

func routeEventsView(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	raw, suffix, hasPage := strings.Cut(strings.TrimPrefix(data, "events:view:"), ":")
	id, err := uuid.Parse(raw)
	if err != nil {
		return false, newValidationError("invalid event id")
	}
	var page uint64
	if hasPage {
		page, err = strconv.ParseUint(suffix, 36, 31)
		if err != nil {
			return false, newValidationError("invalid subscription page")
		}
	}
	return false, h.eventDetailsPage(ctx, target, settings, common.EventID{Value: id}, cb.Message.Chat.Type == "private", int(page))
}

// routeStatsPage dispatches "stats:p:<kind>:..." to the parser for that one
// leaderboard-period kind — split out of a single function (once one long
// nested switch) so each kind's parsing stays independently readable and
// under the complexity budget the rest of this file holds to.
func routeStatsPage(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	ctx = context.WithValue(ctx, statsSampleKey{}, hasSample(data))
	ctx = context.WithValue(ctx, statsFiltersKey{}, strings.HasPrefix(data, "stats:f:"))
	data, order := splitOrder(data)
	ctx = context.WithValue(ctx, statsOrderKey{}, order)
	// The game filter rides as an optional trailing token on every stats
	// callback, so it is taken off here once rather than threaded through
	// each period's own fixed-length parsing.
	data, game := splitGame(data)
	parts := strings.Split(data, ":")
	if len(parts) < 4 {
		return false, newValidationError("invalid leaderboard page callback")
	}
	viewer := common.UserID{Value: cb.From.ID}
	switch parts[2] {
	case "a":
		return routeStatsPageAllTime(h, ctx, target, settings, viewer, parts, game)
	case "y":
		return routeStatsPageYear(h, ctx, target, settings, viewer, parts, game)
	case "m":
		return routeStatsPageMonth(h, ctx, target, settings, viewer, parts, game)
	case "e":
		return routeStatsPageEvent(h, ctx, target, settings, viewer, parts)
	default:
		return false, newValidationError("unknown leaderboard period")
	}
}

func routeStatsPageAllTime(h *UpdateHandler, ctx context.Context, target replyTarget, settings chat.Settings, viewer common.UserID, parts []string, game competition.GameCode) (bool, error) {
	if len(parts) != 4 {
		return false, newValidationError("invalid all-time leaderboard page callback")
	}
	page, parseErr := strconv.Atoi(parts[3])
	if parseErr != nil || page < 0 {
		return false, newValidationError("invalid leaderboard page")
	}
	return false, h.renderLeaderboard(ctx, target, settings, scoring.AllTime().ForGame(game), "g:stats", viewer, page)
}

func routeStatsPageYear(h *UpdateHandler, ctx context.Context, target replyTarget, settings chat.Settings, viewer common.UserID, parts []string, game competition.GameCode) (bool, error) {
	if len(parts) != 6 {
		return false, newValidationError("invalid yearly leaderboard page callback")
	}
	year, yearErr := strconv.Atoi(parts[3])
	page, pageErr := strconv.Atoi(parts[4])
	if yearErr != nil || pageErr != nil || page < 0 {
		return false, newValidationError("invalid yearly leaderboard page")
	}
	back := "g:stats"
	if parts[5] == "y" {
		back = "stats:years"
	}
	return false, h.renderLeaderboard(ctx, target, settings, scoring.ForYear(year).ForGame(game), back, viewer, page)
}

func routeStatsPageMonth(h *UpdateHandler, ctx context.Context, target replyTarget, settings chat.Settings, viewer common.UserID, parts []string, game competition.GameCode) (bool, error) {
	if len(parts) != 6 || len(parts[3]) != 6 {
		return false, newValidationError("invalid monthly leaderboard page callback")
	}
	year, yearErr := strconv.Atoi(parts[3][:4])
	monthInt, monthErr := strconv.Atoi(parts[3][4:])
	page, pageErr := strconv.Atoi(parts[4])
	if yearErr != nil || monthErr != nil || monthInt < 1 || monthInt > 12 || pageErr != nil || page < 0 {
		return false, newValidationError("invalid monthly leaderboard page")
	}
	back := "g:stats"
	if parts[5] == "m" {
		back = fmt.Sprintf("stats:months:%d", year)
	}
	return false, h.renderLeaderboard(ctx, target, settings, scoring.ForMonth(year, time.Month(monthInt)).ForGame(game), back, viewer, page)
}

func routeStatsPageEvent(h *UpdateHandler, ctx context.Context, target replyTarget, settings chat.Settings, viewer common.UserID, parts []string) (bool, error) {
	if len(parts) != 5 {
		return false, newValidationError("invalid event leaderboard page callback")
	}
	id, idErr := uuid.Parse(parts[3])
	page, pageErr := strconv.Atoi(parts[4])
	if idErr != nil || pageErr != nil || page < 0 {
		return false, newValidationError("invalid event leaderboard page")
	}
	return false, h.renderLeaderboard(ctx, target, settings, scoring.ForEvent(common.EventID{Value: id}), "stats:events", viewer, page)
}

// routeEventBetsForUser handles "stats:evbets:u:<eventId>:<userId>" — an
// arbitrary participant picked off routeEventParticipantPicker's list, as
// opposed to "stats:evbets:me:<eventId>"'s always-the-viewer shortcut. The
// subject's display name for the title comes from the same event
// leaderboard the picker itself was built from, so a stale/forged userId
// that never appears in it just renders an empty screen rather
// than guessing a name.
func routeEventBetsForUser(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	parts := strings.Split(strings.TrimPrefix(data, "stats:evbets:u:"), ":")
	if len(parts) != 2 {
		return false, newValidationError("invalid participant bets callback")
	}
	id, idErr := uuid.Parse(parts[0])
	userVal, userErr := strconv.ParseInt(parts[1], 10, 64)
	if idErr != nil || userErr != nil {
		return false, newValidationError("invalid participant bets callback")
	}
	eventID := common.EventID{Value: id}
	subject := common.UserID{Value: userVal}
	viewer := common.UserID{Value: cb.From.ID}

	standings, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForEvent(eventID))
	if err != nil {
		return false, err
	}
	var subjectName string
	for _, s := range standings {
		if s.UserID == subject {
			subjectName = s.DisplayName
			break
		}
	}
	backData := eventParticipantPickerCallback(eventID, 0)
	return false, h.renderEventBets(ctx, target, settings, eventID, subject, subjectName, viewer, backData)
}

func routeEventParticipantPicker(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	parts := strings.Split(strings.TrimPrefix(data, "stats:evpick:"), ":")
	if len(parts) != 2 {
		return false, newValidationError("invalid participant picker callback")
	}
	id, idErr := uuid.Parse(parts[0])
	page, pageErr := strconv.Atoi(parts[1])
	if idErr != nil || pageErr != nil || page < 0 {
		return false, newValidationError("invalid participant picker callback")
	}
	eventID := common.EventID{Value: id}
	return false, h.renderEventParticipantPicker(ctx, target, settings, eventID, page, "stats:event:"+id.String())
}

// parseChartPeriod parses the "<kind>[:...]" tail both stats:chart: and
// stats:rankchart: share — the same period encoding leaderboardPageData
// already uses for pagination, minus the page number neither chart has a
// use for.
func parseChartPeriod(parts []string) (scoring.StatsPeriod, error) {
	if len(parts) == 0 {
		return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
	}
	switch parts[0] {
	case "a":
		return scoring.AllTime(), nil
	case "y":
		if len(parts) != 2 {
			return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
		}
		year, err := strconv.Atoi(parts[1])
		if err != nil {
			return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
		}
		return scoring.ForYear(year), nil
	case "m":
		if len(parts) != 2 {
			return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
		}
		year, month, err := parseYearMonth(parts[1])
		if err != nil {
			return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
		}
		return scoring.ForMonth(year, month), nil
	case "e":
		if len(parts) != 2 {
			return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
		}
		id, err := uuid.Parse(parts[1])
		if err != nil {
			return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
		}
		return scoring.ForEvent(common.EventID{Value: id}), nil
	default:
		return scoring.StatsPeriod{}, newValidationError("invalid chart callback")
	}
}

// routeStatsChart renders/uploads a period's rating (cumulative points)
// chart. Whether it's drawn for everyone or just the caller follows the
// same personal-vs-group signal sendProgressionChart itself resolves.
func routeStatsChart(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	data, game := splitGame(data)
	period, err := parseChartPeriod(strings.Split(strings.TrimPrefix(data, "stats:chart:"), ":"))
	if err != nil {
		return false, err
	}
	period = period.ForGame(game)
	viewer := common.UserID{Value: cb.From.ID}
	return false, h.sendProgressionChart(ctx, target, settings, period, viewer)
}

// routeStatsRankChart is routeStatsChart's sibling for the leaderboard
// position (rank movement) chart.
func routeStatsRankChart(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	data, game := splitGame(data)
	period, err := parseChartPeriod(strings.Split(strings.TrimPrefix(data, "stats:rankchart:"), ":"))
	if err != nil {
		return false, err
	}
	viewer := common.UserID{Value: cb.From.ID}
	return false, h.sendRankChart(ctx, target, settings, period.ForGame(game), viewer)
}

func routeStatsYear(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	data, game := splitGame(data)
	parts := strings.Split(data, ":")
	if len(parts) < 3 || len(parts) > 4 {
		return false, newValidationError("invalid stats year callback")
	}
	year, parseErr := strconv.Atoi(parts[2])
	if parseErr != nil {
		return false, newValidationError("invalid stats year")
	}
	back := "g:stats"
	if len(parts) == 4 && parts[3] == "years" {
		back = "stats:years"
	}
	return false, h.renderLeaderboard(ctx, target, settings, scoring.ForYear(year).ForGame(game), back, common.UserID{Value: cb.From.ID})
}

func routeStatsMonth(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	data, game := splitGame(data)
	parts := strings.Split(data, ":")
	if len(parts) < 3 || len(parts) > 5 {
		return false, newValidationError("invalid stats month callback")
	}
	ym := parts[2]
	year, month, parseErr := parseYearMonth(ym)
	if parseErr != nil {
		return false, newValidationError("invalid month %q", ym)
	}
	back := "g:stats"
	if len(parts) == 5 && parts[3] == "months" {
		backYear, backErr := strconv.Atoi(parts[4])
		if backErr != nil {
			return false, newValidationError("invalid stats month back year")
		}
		back = fmt.Sprintf("stats:months:%d", backYear)
	}
	return false, h.renderLeaderboard(ctx, target, settings, scoring.ForMonth(year, month).ForGame(game), back, common.UserID{Value: cb.From.ID})
}

func routeModeratorsPick(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	page, parseErr := strconv.Atoi(strings.TrimPrefix(data, "moderators:pick:"))
	if parseErr != nil || page < 0 {
		return false, newValidationError("invalid participant page")
	}
	return false, h.participantPickView(ctx, target, settings, page)
}

func routeModeratorsCard(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "moderators:card:"), 36, 64)
	if parseErr != nil {
		return false, newValidationError("invalid moderator id")
	}
	return false, h.moderatorCardView(ctx, target, settings, common.UserID{Value: id})
}

func routeModeratorsPermStart(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, _, parseOk := parsePermWizardData(strings.TrimPrefix(data, "moderators:permstart:"))
	if !parseOk {
		return false, newValidationError("invalid permission wizard payload")
	}
	return false, h.permPresetView(ctx, target, settings, purpose, subject)
}

func routeModeratorsPermPreset(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "moderators:permpreset:"))
	if !parseOk || len(rest) != 1 {
		return false, newValidationError("invalid permission wizard payload")
	}
	var perms []chat.Permission
	switch rest[0] {
	case "full":
		perms = chat.PresetFullAccess()
	case "content":
		perms = chat.PresetContent()
	case "stats":
		perms = chat.PresetStatsOnly()
	case "manual":
		return false, h.permToggleView(ctx, target, settings, purpose, subject, 0)
	default:
		return false, newValidationError("invalid permission preset")
	}
	return false, h.permConfirmView(ctx, target, settings, purpose, subject, permMask(perms))
}

func routeModeratorsPermToggle(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "moderators:permtoggle:"))
	mask, maskOk := 0, false
	if len(rest) == 1 {
		mask, maskOk = parsePermMask(rest[0])
	}
	if !parseOk || !maskOk {
		return false, newValidationError("invalid permission wizard payload")
	}
	return false, h.permToggleView(ctx, target, settings, purpose, subject, mask)
}

func routeModeratorsPermConfirm(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "moderators:permconfirm:"))
	mask, maskOk := 0, false
	if len(rest) == 1 {
		mask, maskOk = parsePermMask(rest[0])
	}
	if !parseOk || !maskOk {
		return false, newValidationError("invalid permission wizard payload")
	}
	return false, h.permConfirmView(ctx, target, settings, purpose, subject, mask)
}

func routeModeratorsPermApply(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "moderators:permapply:"))
	mask, maskOk := 0, false
	if len(rest) == 1 {
		mask, maskOk = parsePermMask(rest[0])
	}
	if !parseOk || !maskOk {
		return false, newValidationError("invalid permission wizard payload")
	}
	perms := permsFromMask(mask)
	switch purpose {
	case permPurposeEditModerator:
		return h.applyEditPermissions(ctx, cb, target, settings, subject, perms)
	case permPurposeAssignNew:
		return h.applyAssignNew(ctx, cb, target, settings, subject, perms)
	default:
		return h.createInvitation(ctx, cb, target, settings, perms)
	}
}

func routeModeratorsInviteRevokeDo(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	if h.Invitations == nil {
		return false, newValidationError("invitations are not configured")
	}
	token := strings.TrimPrefix(data, "moderators:invite:revoke:do:")
	changed, err := h.Invitations.RevokeInvitation(ctx, settings.ChatID, token)
	if err != nil {
		return false, err
	}
	if !changed {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "invitation_revoked", "")
	if err := h.toast(ctx, cb.ID, h.Texts.Get("moderators.invite_revoked", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.moderatorsView(ctx, target, settings)
}

func routeModeratorsRemoveAsk(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "moderators:remove:ask:"), 36, 64)
	if parseErr != nil {
		return false, newValidationError("invalid moderator id")
	}
	removed := common.UserID{Value: id}
	name := h.moderatorName(ctx, settings.ChatID, removed)
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.remove_confirm", settings.Locale), cbModeratorRemoveDo(removed))},
		{h.backButton(settings.Locale, "settings:moderators")},
	}}
	return false, h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("moderators.remove_question", settings.Locale, bold(escapeHTML(name)))), kb)
}

func routeModeratorsRemoveDo(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "moderators:remove:do:"), 36, 64)
	if parseErr != nil {
		return false, newValidationError("invalid moderator id")
	}
	removed := common.UserID{Value: id}
	name := h.moderatorName(ctx, settings.ChatID, removed)
	if err := h.Chats.RemoveModerator(ctx, settings.ChatID, removed); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "moderator_removed", name)
	if err := h.toast(ctx, cb.ID, h.Texts.Get("moderators.updated", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.moderatorsView(ctx, target, settings)
}

func routeSettingsLocale(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	settings, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		nextLocale := common.LocaleEN
		if next.Locale == common.LocaleEN {
			nextLocale = common.LocaleRU
		}
		next.Locale = nextLocale
		return true
	})
	if err != nil {
		return false, err
	}
	newLocale := settings.Locale
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "locale", newLocale.Tag())
	toastText := "✅ Язык: RU"
	if newLocale == common.LocaleEN {
		toastText = "✅ Language: EN"
	}
	if err := h.toast(ctx, cb.ID, toastText); err != nil {
		return false, err
	}
	return true, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
}

func routeSettingsTopTier(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	settings, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.DefaultTopTierOnly = !next.DefaultTopTierOnly
		return true
	})
	if err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "top_tier", tournamentMode(settings.DefaultTopTierOnly, settings.Locale))
	toastText := topTierToastText(h.Texts, settings)
	if err := h.toast(ctx, cb.ID, toastText); err != nil {
		return false, err
	}
	return true, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
}

// routeSettingsAutoSubscribe is the menu row. With several games followed
// it opens the per-game screen; with one (or none) there is nothing to
// choose between, so it toggles that game in place and stays on the menu —
// the same behaviour this row had before the setting was split.
func routeSettingsAutoSubscribe(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	if len(settings.EnabledGames) > 1 {
		return false, h.autoSubscribeView(ctx, target, settings)
	}
	if len(settings.EnabledGames) == 0 {
		// Nothing to subscribe to until a game is followed; say so rather
		// than silently doing nothing to a toggle that was just tapped.
		return false, h.toast(ctx, cb.ID, h.Texts.Get("settings.auto_subscribe_needs_game", settings.Locale))
	}
	updated, err := h.toggleAutoSubscribe(ctx, cb, settings, settings.EnabledGames[0])
	if err != nil {
		return false, err
	}
	return true, h.settingsView(ctx, target, updated, cb.Message.Chat.Type == "private")
}

// routeSettingsAutoSubscribeGame toggles one game from the per-game screen.
func routeSettingsAutoSubscribeGame(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	code := competition.GameCode(strings.TrimPrefix(data, "settings:auto_subscribe:"))
	if !settings.GameEnabled(code) {
		return false, newValidationError("game %q is not enabled for this chat", code)
	}
	updated, err := h.toggleAutoSubscribe(ctx, cb, settings, code)
	if err != nil {
		return false, err
	}
	return true, h.autoSubscribeView(ctx, target, updated)
}

// toggleAutoSubscribe flips one game's auto-subscription, records it in the
// chat's history, and confirms it with a toast naming the game — the same
// tap means something different per game now, so the confirmation has to
// say which one it applied to.
func (h *UpdateHandler) toggleAutoSubscribe(ctx context.Context, cb *CallbackQuery, settings chat.Settings,
	code competition.GameCode) (chat.Settings, error) {
	var on bool
	err := chat.WithSettingsTransaction(ctx, h.Chats, settings.ChatID, func(txCtx context.Context) error {
		current, err := h.Chats.Find(txCtx, settings.ChatID)
		if err != nil {
			return err
		}
		if current != nil {
			settings = *current
		}
		if !settings.GameEnabled(code) {
			return newValidationError("game %q is not enabled for this chat", code)
		}
		on = !settings.AutoSubscribesTo(code)
		if err := h.Chats.SetAutoSubscribeGame(txCtx, settings.ChatID, code, on); err != nil {
			return err
		}
		settings.AutoSubscribeGames = updateGameList(settings.AutoSubscribeGames, code, on)
		return nil
	})
	if err != nil {
		return settings, err
	}

	state, toastKey := "off", "settings.auto_subscribe_off"
	if on {
		state, toastKey = "on", "settings.auto_subscribe_on"
	}
	name := h.Texts.Get(gameShortLabelKey(code), settings.Locale)
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "auto_subscribe", name+":"+state)
	return settings, h.toast(ctx, cb.ID, "✅ "+name+" — "+h.Texts.Get(toastKey, settings.Locale))
}

// routeSettingsFlags switches the country flag beside a Counter-Strike
// team between the match provider's answer and HLTV's.
func routeSettingsFlags(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	settings, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.PreferHLTVFlags = !next.PreferHLTVFlags
		return true
	})
	if err != nil {
		return false, err
	}
	state, toastKey := "provider", "settings.logos_provider"
	if settings.PreferHLTVFlags {
		state, toastKey = "hltv", "settings.logos_hltv"
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "flag_source", state)
	if err := h.toast(ctx, cb.ID, "✅ "+h.Texts.Get(toastKey, settings.Locale)); err != nil {
		return false, err
	}
	return true, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
}

// routeSettingsNotify opens the chat's notification switchboard. The
// callback data is the whole "settings:notify" string, not an empty
// remainder — every exact route here is handed what it matched.
func routeSettingsNotify(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	return false, h.chatNotificationsMenu(ctx, target, settings.ChatID, settings.Locale)
}

// routeSettingsNotifyToggle flips one of those switches.
func routeSettingsNotifyToggle(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	kind := strings.TrimPrefix(data, "settings:notify:")
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "notify", kind)
	if err := h.toast(ctx, cb.ID, "✅ "+h.Texts.Get("notify.chat.title", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.toggleChatNotification(ctx, target, settings.ChatID, settings.Locale, kind)
}

// routeSettingsStreamLanguage cycles the broadcast language between the
// bot's own languages — with only two of them, a picker screen would be a
// pointless extra tap, same reasoning as routeSettingsLocale.
func routeSettingsStreamLanguage(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	settings, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		nextLocale := common.LocaleEN
		if next.StreamLocale() == common.LocaleEN {
			nextLocale = common.LocaleRU
		}
		next.StreamLanguage = nextLocale
		return true
	})
	if err != nil {
		return false, err
	}
	next := settings.StreamLanguage
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "stream_language", next.Tag())
	toast := h.Texts.Get("settings.stream_language_label", settings.Locale, h.localeName(next, settings.Locale))
	if err := h.toast(ctx, cb.ID, "✅ "+toast); err != nil {
		return false, err
	}
	return true, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
}

func routeSettingsGamesToggle(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	action, raw, _ := strings.Cut(strings.TrimPrefix(data, "settings:games:"), ":")
	code := competition.GameCode(raw)
	if !slices.Contains(competition.Games, code) {
		return false, newValidationError("unknown game")
	}
	// Old keyboards have a toggle. New ones carry the intended state to avoid reversing a stale choice.
	if action == "toggle" {
		action = ternary(settings.GameEnabled(code), "off", "on")
	}
	switch action {
	case "review", "off":
		if !settings.GameEnabled(code) {
			return false, h.gamesView(ctx, target, settings)
		}
		if action == "review" {
			return false, h.reviewGameDisable(ctx, target, settings, code)
		}
		return h.requestGameDisable(ctx, cb, target, settings, code)
	case "on":
		updated, err := h.enableGame(ctx, settings, code, &cb.From)
		if err != nil {
			return false, err
		}
		return false, h.gamesView(ctx, target, updated)
	default:
		return false, newValidationError("invalid game action")
	}
}

func routeSettingsDeferMatches(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
	settings, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.PublishMatchesImmediately = !next.PublishMatchesImmediately
		return true
	})
	if err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "defer_matches", h.Texts.Get(ternary(settings.PublishMatchesImmediately, "settings.auto_subscribe_off", "settings.auto_subscribe_on"), settings.Locale))
	return false, h.settingsView(ctx, target, settings, cb.Message.Chat.Type == "private")
}

func routeDashboardRanking(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	return false, h.dashboardRanking(ctx, target, s, common.UserID{Value: cb.From.ID}, data == "g:odds")
}
