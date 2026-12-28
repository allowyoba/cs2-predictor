package telegram

import (
	"context"
	"fmt"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

func (h *UpdateHandler) startLanding(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	return h.privateStatsMenu(withCallbackScope(ctx, callbackScope{}), target, userID, locale)
}

// Keep personal settings usable during a group permission outage.
func (h *UpdateHandler) hasHubAccess(ctx context.Context, user common.UserID) bool {
	if h.isTeamMatchOperator(ctx, user) {
		return true
	}
	limited, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	groups, err := h.managedGroups(limited, user)
	return err == nil && len(groups) != 0
}

func (h *UpdateHandler) adminHub(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	return h.adminLanding(ctx, target, userID, locale, false)
}

func (h *UpdateHandler) adminLanding(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, returning bool) error {
	ctx = withCallbackScope(ctx, callbackScope{})
	groups, err := h.managedGroups(ctx, userID)
	if err != nil {
		return err
	}
	if !h.isTeamMatchOperator(ctx, userID) {
		switch {
		case len(groups) > 1:
			return h.groupPicker(ctx, target, locale, groups, "d:settings")
		case returning:
			return h.privateSettingsMenu(ctx, target, userID, locale)
		case len(groups) == 1:
			return h.openManagedChat(ctx, target, userID, locale, groups[0].ChatID)
		}
		if p := surfaceFrom(ctx); p != nil && p.menu != nil {
			return chat.ErrAccessDenied
		}
		return h.refuse(ctx, target, locale, "d:home")
	}
	var rows [][]InlineButton
	if len(groups) > 0 {
		rows = append(rows, []InlineButton{button(h.Texts.Get("hub.manage", locale), "admin:open:groups")})
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("hub.system", locale), "hub:system")})
	if p := surfaceFrom(ctx); p == nil || p.menu == nil {
		rows = append(rows, []InlineButton{h.backButton(locale, "d:settings")})
	}
	return h.respond(ctx, target, bold(h.Texts.Get("hub.admin", locale)), &InlineKeyboard{InlineKeyboard: rows})
}

// crestSourceLabel is the operator row for which team crests this
// deployment shows.
//
// A deployment-wide answer rather than a personal or a per-chat one: which
// pictures the bot uses is a decision about the product, and the same team
// has to look the same to everybody who sees it.
func (h *UpdateHandler) crestSourceLabel(ctx context.Context, locale common.LocaleCode) string {
	state := h.Texts.Get("settings.logos_provider", locale)
	if h.crestSourceIsHLTV(ctx) {
		state = h.Texts.Get("settings.logos_hltv", locale)
	}
	return h.Texts.Get("settings.logos_label", locale, state)
}

// crestSourceIsHLTV reads the stored choice; anything unreadable is the
// default, because a settings row that errors is worse than one that shows
// what the app is rendering.
func (h *UpdateHandler) crestSourceIsHLTV(ctx context.Context) bool {
	store, ok := h.Chats.(common.BotSettings)
	if !ok {
		return false
	}
	value, err := store.BotSetting(ctx, common.CrestSourceKey)
	if err != nil {
		h.Log.Warn("crest source lookup failed", "error", err)
		return false
	}
	return value == common.CrestSourceHLTV
}

// toggleCrestSource flips it for the whole deployment.
func (h *UpdateHandler) toggleCrestSource(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	if !h.isRootTeamMatchOperator(userID) {
		return h.refuse(ctx, target, locale, "hub:system")
	}
	store, ok := h.Chats.(common.BotSettings)
	if !ok {
		return fmt.Errorf("chat repository does not support deployment settings")
	}
	next := common.CrestSourceHLTV
	if h.crestSourceIsHLTV(ctx) {
		next = "provider"
	}
	if err := store.SetBotSetting(ctx, common.CrestSourceKey, next, userID); err != nil {
		return err
	}
	return h.systemToolsMenu(ctx, target, userID, locale)
}

// systemToolsMenu is the root/delegated-operator panel: a discoverable
// home for surfaces that used to be command-only. Denies anyone else the
// same way every other operator-only screen in this package does.
func (h *UpdateHandler) systemToolsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	if !h.isTeamMatchOperator(ctx, userID) {
		return h.refuse(ctx, target, locale, "d:home")
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("hub.team_matches", locale), "team_matches:list:0")},
	}
	if h.isRootTeamMatchOperator(userID) {
		rows = append(rows,
			[]InlineButton{button(h.Texts.Get("hub.provider_status", locale), "hub:provider_status")},
			[]InlineButton{button(h.Texts.Get("hub.host_status", locale), "hub:host_status")},
			[]InlineButton{button(h.Texts.Get("activity.title", locale), "hub:activity")},
			[]InlineButton{button(h.Texts.Get("delivery.title", locale), "hub:delivery")},
			[]InlineButton{button(h.Texts.Get("hub.outbox", locale), "hub:outbox")},
			[]InlineButton{button(h.Texts.Get("notify.alert.title", locale), "hub:alerts")},
			[]InlineButton{button(h.crestSourceLabel(ctx, locale), "hub:crest_source")},
			[]InlineButton{button(h.Texts.Get("admin.access_queue", locale), "hub:access")},
			[]InlineButton{button(h.miniAppApprovalLabel(ctx, locale), "hub:miniapp_approval")},
			[]InlineButton{button(h.Texts.Get("hub.team_match_operators", locale), "hub:team_match_operators")},
		)
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "admin:open")})
	return h.respond(ctx, target, bold(h.Texts.Get("hub.system_title", locale)), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) miniAppApprovalLabel(ctx context.Context, locale common.LocaleCode) string {
	store, _ := h.Chats.(common.BotSettings)
	required, err := common.MiniAppApprovalRequired(ctx, store)
	state := h.Texts.Get("settings.miniapp_approval.off", locale)
	if err != nil {
		state = h.Texts.Get("settings.miniapp_approval.unknown", locale)
	} else if required {
		state = h.Texts.Get("settings.miniapp_approval.on", locale)
	}
	return h.Texts.Get("settings.miniapp_approval.label", locale, state)
}
func (h *UpdateHandler) toggleMiniAppApproval(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	if !h.isRootTeamMatchOperator(userID) {
		return h.refuse(ctx, target, locale, "hub:system")
	}
	store, ok := h.Chats.(common.BotSettings)
	if !ok {
		return fmt.Errorf("chat repository does not support deployment settings")
	}
	required, err := common.MiniAppApprovalRequired(ctx, store)
	if err != nil {
		return err
	}
	next := "true"
	if required {
		next = "false"
	}
	if err := store.SetBotSetting(ctx, common.MiniAppApprovalRequiredKey, next, userID); err != nil {
		return err
	}
	if h.Metrics != nil {
		h.Metrics.RecordAdminAction("miniapp_approval_toggle", "success")
	}
	return h.systemToolsMenu(ctx, target, userID, locale)
}
