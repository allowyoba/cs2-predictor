package telegram

import (
	"context"
	"fmt"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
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
	rows = append(rows, []InlineButton{button(h.Texts.Get("hub.system", locale), "ops:home")})
	if p := surfaceFrom(ctx); p == nil || p.menu == nil {
		rows = append(rows, []InlineButton{h.backButton(locale, "d:settings")})
	}
	return h.respond(ctx, target, bold(h.Texts.Get("hub.admin", locale)), &InlineKeyboard{InlineKeyboard: rows})
}

// systemToolsMenu is the root/delegated-operator panel: a discoverable
// home for surfaces that used to be command-only. Denies anyone else the
// same way every other operator-only screen in this package does.
func (h *UpdateHandler) systemToolsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	if !h.isTeamMatchOperator(ctx, userID) {
		return h.refuse(ctx, target, locale, "d:home")
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("hub.team_matches", locale), "review:list:0")},
	}
	if h.isRootTeamMatchOperator(userID) {
		rows = append(rows,
			[]InlineButton{button(h.Texts.Get("hub.provider_status", locale), "ops:provider_status")},
			[]InlineButton{button(h.Texts.Get("hub.host_status", locale), "ops:host_status")},
			[]InlineButton{button(h.Texts.Get("activity.title", locale), "ops:activity")},
			[]InlineButton{button(h.Texts.Get("delivery.title", locale), "ops:delivery")},
			[]InlineButton{button(h.Texts.Get("hub.outbox", locale), "ops:outbox")},
			[]InlineButton{button(h.Texts.Get("notify.alert.title", locale), "ops:alerts")},
			[]InlineButton{h.systemSettingButton(ctx, locale, "logos")},
			[]InlineButton{button(h.Texts.Get("admin.access_queue", locale), "ops:access")},
			[]InlineButton{h.systemSettingButton(ctx, locale, "approval")},
			[]InlineButton{button(h.Texts.Get("hub.team_match_operators", locale), "ops:team_match_operators")},
		)
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "admin:open")})
	return h.respond(ctx, target, bold(h.Texts.Get("hub.system_title", locale)), &InlineKeyboard{InlineKeyboard: rows})
}

type systemSetting struct {
	key               common.BotSettingKey
	enabled, disabled string
	label, on, off    string
}

var systemSettings = map[string]systemSetting{
	"approval": {common.MiniAppApprovalRequiredKey, "true", "false", "settings.miniapp_approval.label", "settings.miniapp_approval.on", "settings.miniapp_approval.off"},
	"logos":    {common.CrestSourceKey, common.CrestSourceHLTV, "provider", "settings.logos_label", "settings.logos_hltv", "settings.logos_provider"},
}

func (h *UpdateHandler) systemSettingButton(ctx context.Context, locale common.LocaleCode, name string) InlineButton {
	spec := systemSettings[name]
	state := "settings.miniapp_approval.unknown"
	route := "ops:home"
	if store, ok := h.Chats.(common.BotSettings); ok {
		if value, err := store.BotSetting(ctx, spec.key); err == nil {
			on := value == spec.enabled
			state = ternary(on, spec.on, spec.off)
			route = "ops:review:" + name + ternary(on, ":off", ":on")
		}
	}
	return button(h.Texts.Get(spec.label, locale, h.Texts.Get(state, locale)), route)
}

func validSystemAction(parts []string) bool {
	return len(parts) == 4 && parts[0] == "ops" && (parts[1] == "review" || parts[1] == "apply") && (parts[3] == "on" || parts[3] == "off")
}

func (h *UpdateHandler) systemSettingAction(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, data string) error {
	if !h.isRootTeamMatchOperator(userID) {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	parts := strings.Split(data, ":")
	if !validSystemAction(parts) {
		return newValidationError("invalid system action")
	}
	name := parts[2]
	spec, ok := systemSettings[name]
	if !ok {
		return newValidationError("invalid system setting")
	}
	store, ok := h.Chats.(common.BotSettings)
	if !ok {
		return fmt.Errorf("chat repository does not support deployment settings")
	}
	value, err := store.BotSetting(ctx, spec.key)
	if err != nil {
		return err
	}
	on := parts[3] == "on"
	if (value == spec.enabled) == on {
		return h.systemToolsMenu(ctx, target, userID, locale)
	}
	if parts[1] == "review" {
		key := ternary(on, "ops.approval.on", "ops.approval.off")
		if name == "logos" {
			key = ternary(on, "ops.logos.on", "ops.logos.off")
		}
		text := h.Texts.Get(key, locale)
		return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: [][]InlineButton{
			{button(h.Texts.Get("bulk.apply", locale), "ops:apply:"+name+":"+parts[3])},
			{h.backButton(locale, "ops:home")},
		}})
	}
	if err := store.SetBotSetting(ctx, spec.key, ternary(on, spec.enabled, spec.disabled), userID); err != nil {
		return err
	}
	if name == "approval" && h.Metrics != nil {
		h.Metrics.RecordAdminAction("miniapp_approval_toggle", "success")
	}
	return h.systemToolsMenu(ctx, target, userID, locale)
}
