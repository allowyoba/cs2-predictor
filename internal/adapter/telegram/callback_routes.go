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
	{match: exact("cfg:root"), guard: guardManager, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
		return false, h.settingsView(ctx, target, settings)
	}},
	{match: prefixed("cfg:section:"), guard: guardManager, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		if settingsCategoryForCallback(data) == "" {
			return true, h.expiredButton(ctx, cb.ID, settings.Locale)
		}
		return false, h.settingsView(ctx, target, settings)
	}},

	{match: exact("cfg:odds"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).oddsSettings)},
	{match: func(data string) bool { return data == "cfg:odds:enable:on" || data == "cfg:odds:enable:off" }, guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
		return h.setOddsEnabled(ctx, cb, target, s, data == "cfg:odds:enable:on")
	}},
	{match: prefixed("cfg:odds:pick:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
		return false, h.oddsPicker(ctx, target, s, strings.TrimPrefix(data, "cfg:odds:pick:"))
	}},
	{match: prefixed("cfg:odds:review:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
		return false, h.reviewOddsChoice(ctx, target, s, data)
	}},
	{match: func(data string) bool { return previewKind(data) != "" }, guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		if err := h.setChatNotification(ctx, cb, settings.ChatID, previewKind(data), strings.HasSuffix(data, ":on")); err != nil {
			return false, err
		}
		return false, h.oddsPicker(ctx, target, settings, "sources")
	}},
	{match: prefixed("cfg:odds:policy:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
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
	{match: prefixed("rank:k:"), guard: guardGroupMember, handle: routeStatsPage},
	{match: exact("g:rank"), handle: routeDashboardRanking},
	{match: exact("g:odds"), handle: routeDashboardRanking},
	{match: exact("g:results"), handle: simple((*UpdateHandler).groupResults)},
	{match: exact("g:events"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, _ string) (bool, error) {
		return false, h.subscribedEvents(ctx, target, s, false)
	}},
	{match: exact("g:home"), handle: routeMenuMain},
	{match: exact("g:stats"), handle: simple((*UpdateHandler).statsMenu)},
	{match: exact("admin:events"), handle: simple((*UpdateHandler).eventMenu)},
	{match: exact("admin:targets"), guard: guardPermission(chat.PermissionManageMatches), handle: simple((*UpdateHandler).targetsMenu)},
	{match: exact("fl:search"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.requestTargetSearch(ctx, cb, settings)
	}},
	{match: prefixed("fl:browse:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.browseTargets(ctx, target, settings, browseTeams, parseBrowsePage(data, "fl:browse:"))
	}},
	{match: prefixed("fl:pbrowse:"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.browseTargets(ctx, target, settings, browsePlayers, parseBrowsePage(data, "fl:pbrowse:"))
	}},
	{match: exact("fl:psearch"), guard: guardPermission(chat.PermissionManageMatches), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.requestPlayerSearch(ctx, cb, settings)
	}},
	{match: prefixed("fl:"), guard: guardPermission(chat.PermissionManageMatches), handle: (*UpdateHandler).followAction},
	{match: exact("tour:add"), guard: guardPermission(chat.PermissionManageEvents), handle: simple((*UpdateHandler).eventAddMenu)},
	{match: prefixed("tour:add:"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		_, game := splitGame(data)
		return false, h.eventAddGameMenu(ctx, target, settings, game)
	}},
	{match: prefixed("tour:search"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		_, game := splitGame(data)
		scoped, err := eventGameSettings(settings, game)
		if err != nil {
			return false, err
		}
		return false, h.requestEventSearch(ctx, cb, scoped)
	}},
	{match: prefixed("tour:browse:"), guard: guardPermission(chat.PermissionManageEvents), handle: routeEventsBrowse},
	{match: func(data string) bool {
		return data == "tour:cleanup" || strings.HasPrefix(data, "tour:cleanup:page:")
	}, guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.cleanupMenu(ctx, target, settings, parseBrowsePage(data, "tour:cleanup:page:"))
	}},
	{match: exact("tour:cleanup:go"), guard: guardPermission(chat.PermissionManageEvents), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.cleanupFinished(ctx, cb, target, settings)
	}},
	{match: func(data string) bool {
		return data == "tour:list" || strings.HasPrefix(data, "tour:list:") || data == "tour:read" || strings.HasPrefix(data, "tour:read:")
	}, handle: routeTournamentList},
	{match: prefixed("tour:v:"), handle: routeEventsView},
	{match: prefixed("tour:m:"), handle: routeEventsView},
	{match: prefixed("mf:p:"), guard: guardPermission(chat.PermissionManageEvents), handle: routeMajorChange},
	{match: prefixed("mf:a:"), guard: guardPermission(chat.PermissionManageEvents), handle: routeMajorChange},
	{match: prefixed("mf:d:"), guard: guardPermission(chat.PermissionViewStats), handle: routeMajorFinalDiagnostics},
	{match: prefixed("rank:j"), guard: guardGroupMember, handle: routeMajorFinalBoard},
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
		return false, h.rulesView(ctx, target, settings, "rank:p:"+strings.TrimPrefix(data, "sr:"))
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
	{match: prefixed("rank:p:"), handle: routeStatsPage},
	{match: prefixed("rank:x:"), handle: routeStatsPage},
	{match: exact("rank:years"), handle: simple((*UpdateHandler).yearMenu)},
	{match: prefixed("rank:months:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		year, _ := strconv.Atoi(strings.TrimPrefix(data, "rank:months:"))
		return false, h.monthMenu(ctx, target, settings, year)
	}},
	{match: digestPeriodAction, handle: routeDigestPeriod},
	{match: prefixed("stats:notif:event:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		id, err := uuid.Parse(strings.TrimPrefix(data, "stats:notif:event:"))
		if err != nil {
			return false, newValidationError("invalid event id")
		}
		notifTarget := sendTarget(settings.ChatID, cb.Message.MessageThreadID)
		return false, h.renderLeaderboard(ctx, notifTarget, settings, scoring.ForEvent(common.EventID{Value: id}), "rank:events:0", common.UserID{Value: cb.From.ID})
	}},
	{match: prefixed("stats:notif:mine:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		id, err := uuid.Parse(strings.TrimPrefix(data, "stats:notif:mine:"))
		if err != nil {
			return false, newValidationError("invalid event id")
		}
		notifTarget := sendTarget(settings.ChatID, cb.Message.MessageThreadID)
		return false, h.personalStats(ctx, notifTarget, settings, cb.From, common.EventID{Value: id})
	}},
	{match: prefixed("rank:events:"), handle: func(h *UpdateHandler, ctx context.Context, _ *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.eventStatsMenu(ctx, target, settings, parseBrowsePage(data, "rank:events:"))
	}},
	{match: prefixed("rank:f:"), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.routeFollowYear(ctx, cb, target, settings, data)
	}},

	{match: exact("rank:follows"), guard: guardGroupMember, handle: simple((*UpdateHandler).targetStatsMenu)},
	{match: prefixed("rank:b"), guard: guardGroupMember, handle: routeEventDetail},
	{match: prefixed("rank:c:"), guard: guardGroupMember, handle: routeStatsPage},
	{match: prefixed("rank:r:"), guard: guardGroupMember, handle: routeStatsPage},
	// guardManager (not the stricter guardTelegramAdmin the moderators:*
	// mutation routes below use): seeing who the other moderators are is
	// harmless for an existing moderator to know, but was previously
	// reachable with no check at all — including via a forged/replayed
	// callback_data naming an arbitrary chat this caller doesn't belong to
	// — disclosing that chat's moderator roster (names, usernames, ids).
	{match: exact("cfg:moderators"), guard: guardManager, handle: simple((*UpdateHandler).moderatorsView)},
	{match: exact("bulk:menu"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.bulkMenu(ctx, cb, target, settings)
	}},
	{match: prefixed("bulk:ask:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).bulkConfirm},
	{match: prefixed("bulk:do:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).bulkConfirm},
	{match: exact("cfg:timezone"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).timezoneView)},
	{match: prefixed("cfg:tz:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setTimezone(ctx, cb, target, settings, strings.TrimPrefix(data, "cfg:tz:"))
	}},
	{match: exact("cfg:history"), guard: guardPermission(chat.PermissionViewStats), handle: simple((*UpdateHandler).historyView)},
	// Appointing/removing a moderator or editing their permissions is
	// Telegram-admin-only (see chat.Permission's doc comment) — a moderator
	// must never be able to manage other moderators.
	{match: exact("access:add"), guard: guardTelegramAdmin, handle: simple((*UpdateHandler).assignMenuView)},
	{match: prefixed("access:pick:"), guard: guardTelegramAdmin, handle: routeModeratorsPick},
	{match: prefixed("access:card:"), guard: guardTelegramAdmin, handle: routeModeratorsCard},
	{match: prefixed("access:start:"), guard: guardTelegramAdmin, handle: routeModeratorsPermStart},
	{match: prefixed("access:preset:"), guard: guardTelegramAdmin, handle: routeModeratorsPermPreset},
	{match: prefixed("access:select:"), guard: guardTelegramAdmin, handle: routeModeratorsPermToggle},
	{match: prefixed("access:review:"), guard: guardTelegramAdmin, handle: routeModeratorsPermConfirm},
	{match: prefixed("access:i:"), guard: guardTelegramAdmin, handle: routeCreateInvitation},
	{match: prefixed("access:apply:"), guard: guardTelegramAdmin, handle: routeModeratorsPermApply},
	{match: prefixed("access:revoke:ask:"), guard: guardTelegramAdmin, handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.invitationRevokeAskView(ctx, target, settings, strings.TrimPrefix(data, "access:revoke:ask:"))
	}},
	{match: prefixed("access:revoke:do:"), guard: guardTelegramAdmin, handle: routeModeratorsInviteRevokeDo},
	{match: prefixed("access:remove:ask:"), guard: guardTelegramAdmin, handle: routeModeratorsRemoveAsk},
	{match: prefixed("access:remove:do:"), guard: guardTelegramAdmin, handle: routeModeratorsRemoveDo},

	{match: prefixed("ask:"), guard: guardTelegramAdmin, handle: (*UpdateHandler).setupSurvey},
	{match: exact("cfg:survey"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).surveyMenu)},
	{match: prefixed("cfg:survey:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).surveyQuestion},
	{match: exact("cfg:scoring"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).pointsModeView)},
	{match: prefixed("cfg:scoring:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setPointsMode(ctx, cb, target, settings, competition.PointsMode(strings.TrimPrefix(data, "cfg:scoring:")))
	}},
	{match: prefixed("cfg:exact_tiebreak:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: prefixed("cfg:quiet_silent:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: prefixed("cfg:match_updates:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: prefixed("cfg:ai_ranked:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: prefixed("cfg:result_format:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: exact("cfg:event_table"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: prefixed("cfg:event_table:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: exact("cfg:notification_mode"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: prefixed("cfg:notification_mode:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: reportOptionRoute},
	{match: exact("cfg:result_lists"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).resultListVisibilityView)},
	{match: prefixed("cfg:result_lists:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setResultListVisibility(ctx, cb, target, settings, strings.TrimPrefix(data, "cfg:result_lists:"))
	}},
	{match: exact("cfg:result_size"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).resultSizeView)},
	{match: prefixed("cfg:result_size:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setResultSize(ctx, cb, target, settings, strings.TrimPrefix(data, "cfg:result_size:"))
	}},
	{match: prefixed("cfg:locale:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsLocale},
	{match: prefixed("cfg:defer_matches:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: prefixed("cfg:top_tier:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: exact("cfg:auto_subscribe"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsAutoSubscribe},
	{match: prefixed("cfg:auto_subscribe:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsAutoSubscribeGame},
	{match: exact("cfg:quiet"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).quietHoursView)},
	{match: prefixed("cfg:quiet:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return h.setQuietHours(ctx, cb, target, settings, strings.TrimPrefix(data, "cfg:quiet:"))
	}},
	{match: prefixed("cfg:flags:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: (*UpdateHandler).setGroupRule},
	{match: prefixed("cfg:year:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.electionView(ctx, target, settings, strings.TrimPrefix(data, "cfg:year:"))
	}},
	{match: exact("cfg:presets"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.notificationPresets(ctx, target, settings, "", false)
	}},
	{match: prefixed("cfg:preset:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.notificationPresets(ctx, target, settings, strings.TrimPrefix(data, "cfg:preset:"), false)
	}},
	{match: prefixed("cfg:presetapply:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.notificationPresets(ctx, target, settings, strings.TrimPrefix(data, "cfg:presetapply:"), true)
	}},
	{match: exact("cfg:notify"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsNotify},
	{match: prefixed("cfg:pollmedia:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.setPollMedia(ctx, target, settings.ChatID, settings.Locale, strings.TrimPrefix(data, "cfg:pollmedia:"))
	}},
	{match: prefixed("cfg:notifycat:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: func(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
		return false, h.chatPreferenceCategoryMenu(ctx, target, settings.ChatID, settings.Locale, strings.TrimPrefix(data, "cfg:notifycat:"))
	}},
	{match: prefixed("cfg:pref:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsPreference},
	{match: prefixed("cfg:stream_language:"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsLocale},
	{match: exact("cfg:games"), guard: guardPermission(chat.PermissionManageGroupSettings), handle: simple((*UpdateHandler).gamesView)},
	{match: gameSettingAction, guard: guardPermission(chat.PermissionManageGroupSettings), handle: routeSettingsGame},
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
	managed := strings.HasPrefix(data, "tour:m:") && cb.Message.Chat.Type == "private"
	raw, suffix, hasPage := strings.Cut(data[len("tour:m:"):], ":")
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
	if target.topicID != nil && target.chatID.Value < 0 {
		allowed, err := h.Authorization.HasPermission(ctx, settings.ChatID, common.UserID{Value: cb.From.ID}, chat.PermissionManageEvents)
		if err != nil || !allowed {
			target.topicID = nil
		}
	}
	return false, h.eventDetailsPage(ctx, target, settings, common.EventID{Value: id}, managed, int(page))
}

type rankingPage struct {
	period scoring.StatsPeriod
	page   int
	back   string
}

func parseRankingPage(data string) (rankingPage, error) {
	var board rankingPage
	invalid := newValidationError("invalid ranking page")
	base, _ := splitOrder(data)
	base, game := splitGame(base)
	parts := strings.Split(base, ":")
	if len(parts) < 4 {
		return board, invalid
	}
	if parts[2] == "e" {
		id, page, back, err := parseEventBoard(parts)
		if err != nil {
			return board, err
		}
		return rankingPage{scoring.ForEvent(id), page, back}, nil
	}
	board.back = "g:stats"
	var number string
	if parts[2] == "a" && len(parts) == 4 {
		board.period = scoring.AllTime()
		number = parts[3]
	} else if len(parts) == 6 {
		period, back, err := calendarRanking(parts[2], parts[3], parts[5])
		if err != nil {
			return board, err
		}
		board.period, board.back = period, back
		number = parts[4]
	} else {
		return board, invalid
	}
	page, err := strconv.ParseUint(number, 10, 31)
	if err != nil {
		return board, invalid
	}
	board.page = int(page)
	board.period = board.period.ForGame(game)
	return board, nil
}

func calendarRanking(kind, value, source string) (scoring.StatsPeriod, string, error) {
	invalid := newValidationError("invalid calendar ranking")
	if kind != "m" && kind != "y" || source != "r" && source != kind {
		return scoring.StatsPeriod{}, "", invalid
	}
	date, err := time.Parse(ternary(kind == "m", "200601", "2006"), value)
	if err != nil {
		return scoring.StatsPeriod{}, "", invalid
	}
	year := date.Year()
	if kind == "y" {
		return scoring.ForYear(year), ternary(source == "y", "rank:years", "g:stats"), nil
	}
	return scoring.ForMonth(year, date.Month()), ternary(source == "m", fmt.Sprintf("rank:months:%d", year), "g:stats"), nil
}

func routeStatsPage(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	board, err := parseRankingPage(data)
	if err != nil {
		return false, err
	}
	viewer := common.UserID{Value: cb.From.ID}
	if strings.HasPrefix(data, "rank:c:") || strings.HasPrefix(data, "rank:r:") {
		return false, h.sendRankingChart(ctx, target, settings, board.period, viewer, strings.HasPrefix(data, "rank:r:"), "rank:p:"+data[len("rank:c:"):])
	}
	ctx = context.WithValue(ctx, oddsBoardKey{}, strings.HasPrefix(data, "rank:k:"))
	ctx = context.WithValue(ctx, statsSampleKey{}, hasSample(data))
	ctx = context.WithValue(ctx, statsFiltersKey{}, strings.HasPrefix(data, "rank:x:"))
	_, order := splitOrder(data)
	ctx = context.WithValue(ctx, statsOrderKey{}, order)
	return false, h.renderLeaderboard(ctx, target, settings, board.period, board.back, viewer, board.page)
}

// Published digests contain only a bare year or month.
func digestPeriodAction(data string) bool {
	return strings.Count(data, ":") == 2 && (strings.HasPrefix(data, "stats:year:") || strings.HasPrefix(data, "stats:month:"))
}

func routeDigestPeriod(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	layout := "2006"
	if strings.HasPrefix(data, "stats:month:") {
		layout = "2006-01"
	}
	d, err := time.Parse(layout, strings.Split(data, ":")[2])
	if err != nil {
		return false, newValidationError("invalid digest period")
	}
	period := scoring.ForYear(d.Year())
	if layout == "2006-01" {
		period = scoring.ForMonth(d.Year(), d.Month())
	}
	return false, h.renderLeaderboard(ctx, target, settings, period, "g:stats", common.UserID{Value: cb.From.ID})
}

func routeModeratorsPick(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	page, parseErr := strconv.Atoi(strings.TrimPrefix(data, "access:pick:"))
	if parseErr != nil || page < 0 {
		return false, newValidationError("invalid participant page")
	}
	return false, h.participantPickView(ctx, target, settings, page)
}

func routeModeratorsCard(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "access:card:"), 36, 64)
	if parseErr != nil {
		return false, newValidationError("invalid moderator id")
	}
	return false, h.moderatorCardView(ctx, target, settings, common.UserID{Value: id})
}

func routeModeratorsPermStart(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, _, parseOk := parsePermWizardData(strings.TrimPrefix(data, "access:start:"))
	if !parseOk {
		return false, newValidationError("invalid permission wizard payload")
	}
	return false, h.permPresetView(ctx, target, settings, purpose, subject)
}

func routeModeratorsPermPreset(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "access:preset:"))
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
		mask := 0
		if purpose == permPurposeEditModerator {
			id, err := parseBase36UserID(subject)
			if err != nil {
				return false, err
			}
			current, err := h.Chats.ModeratorPermissions(ctx, settings.ChatID, id)
			if err != nil {
				return false, err
			}
			mask = permMask(current)
		}
		return false, h.permToggleView(ctx, target, settings, purpose, subject, mask)
	default:
		return false, newValidationError("invalid permission preset")
	}
	return false, h.permConfirmView(ctx, target, settings, purpose, subject, permMask(perms))
}

func routeModeratorsPermToggle(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "access:select:"))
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
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "access:review:"))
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
	purpose, subject, rest, parseOk := parsePermWizardData(strings.TrimPrefix(data, "access:apply:"))
	fields := 1
	if purpose == permPurposeEditModerator {
		fields = 2
	}
	if !parseOk || len(rest) != fields {
		return false, newValidationError("invalid permission wizard payload")
	}
	mask, ok := parsePermMask(rest[0])
	if !ok {
		return false, newValidationError("invalid permissions")
	}
	perms := permsFromMask(mask)
	switch purpose {
	case permPurposeEditModerator:
		expected, ok := parsePermMask(rest[1])
		if !ok {
			return false, newValidationError("invalid original permissions")
		}
		return h.applyEditPermissions(ctx, cb, target, settings, subject, perms, expected)
	case permPurposeAssignNew:
		return h.applyAssignNew(ctx, cb, target, settings, subject, perms)
	default:
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
}

func routeModeratorsInviteRevokeDo(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	if h.Invitations == nil {
		return false, newValidationError("invitations are not configured")
	}
	token := strings.TrimPrefix(data, "access:revoke:do:")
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
	id, parseErr := strconv.ParseInt(strings.TrimPrefix(data, "access:remove:ask:"), 36, 64)
	if parseErr != nil {
		return false, newValidationError("invalid moderator id")
	}
	removed := common.UserID{Value: id}
	name := h.moderatorName(ctx, settings.ChatID, removed)
	current, err := h.Chats.ModeratorPermissions(ctx, settings.ChatID, removed)
	if err != nil {
		return false, err
	}
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.remove_confirm", settings.Locale), cbModeratorRemoveDo(removed, permMask(current)))},
		{h.backButton(settings.Locale, cbModeratorCard(removed))},
	}}
	return false, h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("moderators.remove_question", settings.Locale, bold(escapeHTML(name)))), kb)
}

func routeModeratorsRemoveDo(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	raw, original, _ := strings.Cut(strings.TrimPrefix(data, "access:remove:do:"), ":")
	expected, ok := parsePermMask(original)
	id, err := strconv.ParseInt(raw, 36, 64)
	if err != nil || id <= 0 || !ok {
		return false, newValidationError("invalid moderator removal")
	}
	removed := common.UserID{Value: id}
	name := h.moderatorName(ctx, settings.ChatID, removed)
	changed, err := h.changeModeratorIfCurrent(ctx, settings.ChatID, removed, expected, func(tx context.Context) error { return h.Chats.RemoveModerator(tx, settings.ChatID, removed) })
	if err != nil {
		return false, err
	}
	if !changed {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "moderator_removed", name)
	if err := h.toast(ctx, cb.ID, h.Texts.Get("moderators.updated", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.moderatorsView(ctx, target, settings)
}

func routeSettingsLocale(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	key, raw, _ := strings.Cut(strings.TrimPrefix(data, "cfg:"), ":")
	lang := common.LocaleCode(raw)
	if lang != common.LocaleRU && lang != common.LocaleEN {
		return false, newValidationError("invalid language")
	}
	stream := key == "stream_language"
	changed := false
	settings, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		field := &next.Locale
		if stream {
			field = &next.StreamLanguage
		}
		changed = *field != lang
		*field = lang
		return changed
	})
	if err != nil {
		return false, err
	}
	if changed {
		h.logAdminAction(ctx, settings.ChatID, &cb.From, key, lang.Tag())
	}
	label := ternary(stream, "settings.stream_language_label", "settings.language_label")
	toast := h.Texts.Get(label, settings.Locale, h.localeName(lang, settings.Locale))
	if err := h.toast(ctx, cb.ID, "✓ "+toast); err != nil {
		return false, err
	}
	return true, h.settingsView(ctx, target, settings)
}

func routeSettingsAutoSubscribe(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, _ string) (bool, error) {
	if len(settings.EnabledGames) == 0 {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("settings.auto_subscribe_needs_game", settings.Locale))
	}
	return false, h.autoSubscribeView(ctx, target, settings)
}

func routeSettingsAutoSubscribeGame(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	game, state, ok := strings.Cut(strings.TrimPrefix(data, "cfg:auto_subscribe:"), ":")
	if !ok || (state != "on" && state != "off") {
		return false, newValidationError("invalid subscription")
	}
	code := competition.GameCode(game)
	on := state == "on"
	var changed bool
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
		changed = settings.AutoSubscribesTo(code) != on
		if !changed {
			return nil
		}
		if err := h.Chats.SetAutoSubscribeGame(txCtx, settings.ChatID, code, on); err != nil {
			return err
		}
		settings.AutoSubscribeGames = updateGameList(settings.AutoSubscribeGames, code, on)
		return nil
	})
	if err != nil {
		return false, err
	}

	if changed {
		state, toastKey := "off", "settings.auto_subscribe_off"
		if on {
			state, toastKey = "on", "settings.auto_subscribe_on"
		}
		name := h.Texts.Get(gameShortLabelKey(code), settings.Locale)
		h.logAdminAction(ctx, settings.ChatID, &cb.From, "auto_subscribe", name+":"+state)
		if err := h.toast(ctx, cb.ID, "✅ "+name+" — "+h.Texts.Get(toastKey, settings.Locale)); err != nil {
			return false, err
		}
	}
	if len(settings.EnabledGames) == 1 {
		return changed, h.settingsView(ctx, target, settings)
	}
	return changed, h.autoSubscribeView(ctx, target, settings)
}

// routeSettingsNotify opens the chat's notification switchboard. The
// callback data is the whole "cfg:notify" string, not an empty
// remainder — every exact route here is handed what it matched.
func routeSettingsNotify(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	return false, h.chatNotificationsMenu(ctx, target, settings.ChatID, settings.Locale)
}

func routeSettingsPreference(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	kind, on, err := parsePreference(strings.TrimPrefix(data, "cfg:pref:"))
	if err != nil {
		return false, err
	}
	if err = h.setChatNotification(ctx, cb, settings.ChatID, common.ChatNotificationKind(kind), on); err != nil {
		return false, err
	}
	return false, h.chatPreferenceCategoryMenu(ctx, target, settings.ChatID, settings.Locale, common.PreferenceCategory(common.ScopeChat, kind))
}

func routeSettingsGame(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	action, raw, _ := strings.Cut(strings.TrimPrefix(data, "cfg:games:"), ":")
	code := competition.GameCode(raw)
	if !slices.Contains(competition.Games, code) {
		return false, newValidationError("unknown game")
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

func routeDashboardRanking(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	return false, h.dashboardRanking(ctx, target, s, common.UserID{Value: cb.From.ID}, data == "g:odds")
}

func gameSettingAction(data string) bool {
	return strings.HasPrefix(data, "cfg:games:review:") || strings.HasPrefix(data, "cfg:games:on:") || strings.HasPrefix(data, "cfg:games:off:")
}
