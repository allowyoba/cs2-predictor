package telegram

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// Copying one chat's configuration onto every other chat the same person
// manages. Someone running a handful of communities sets them up the same
// way; without this they walk the same three settings through every panel
// by hand, and the panels drift apart the moment they miss one.
//
// The three settings here are exactly the ones on the settings screen that
// are safe to copy: preferences with no per-chat identity. Subscriptions,
// moderators and topics deliberately stay out — those name things that only
// exist in one chat.

// bulkSetting names a copyable setting. Kind doubles as the callback
// discriminator, the i18n key suffix, and the admin-history kind, so adding
// one is a single entry plus two bundle lines.
type bulkSetting struct {
	kind  string
	apply func(source chat.Settings, target *chat.Settings)
	// value renders what is about to be copied, for the confirmation
	// screen and the history entry. Rendered in the SOURCE chat's locale:
	// it describes the source's setting, not the target's.
	value func(source chat.Settings) string
}

func bulkSettings() []bulkSetting {
	return []bulkSetting{
		{
			kind:  "locale",
			apply: func(s chat.Settings, t *chat.Settings) { t.Locale = s.Locale },
			value: func(s chat.Settings) string { return s.Locale.Tag() },
		},
		{
			kind:  "timezone",
			apply: func(s chat.Settings, t *chat.Settings) { t.Timezone = s.Timezone },
			value: func(s chat.Settings) string { return s.Timezone },
		},
		{
			kind:  "top_tier",
			apply: func(s chat.Settings, t *chat.Settings) { t.DefaultTopTierOnly = s.DefaultTopTierOnly },
			value: func(s chat.Settings) string { return tournamentMode(s.DefaultTopTierOnly, s.Locale) },
		},
	}
}

// bulkSettingKey reuses the change-history labels: they are already the
// plain nouns for these three settings in both bundles, and keeping one
// label per setting means the confirmation screen and the history entry it
// produces can never disagree.
func bulkSettingKey(kind string) string { return historyKindKey(kind) }

func findBulkSetting(kind string) (bulkSetting, bool) {
	for _, s := range bulkSettings() {
		if s.kind == kind {
			return s, true
		}
	}
	return bulkSetting{}, false
}

func (h *UpdateHandler) bulkTargets(ctx context.Context, user common.UserID, source common.ChatID) ([]chat.ManagedChatSummary, error) {
	groups, err := chat.CheckedManagedChats(ctx, h.Chats, user, func(ctx context.Context, id common.ChatID) (bool, error) {
		if id == source {
			return false, nil
		}
		return h.Authorization.HasPermission(ctx, id, user, chat.PermissionManageGroupSettings)
	})
	if err != nil {
		return nil, err
	}
	// last_confirmed_at may change while this preview is on screen.
	slices.SortFunc(groups, func(a, b chat.ManagedChatSummary) int { return cmp.Compare(a.ChatID.Value, b.ChatID.Value) })
	return groups, nil
}

// bulkMenu offers one button per copyable setting, each labelled with the
// value that would be copied — the user should not have to go back and
// look up what they are about to spread.
func (h *UpdateHandler) bulkMenu(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) error {
	userID := common.UserID{Value: cb.From.ID}
	targets, err := h.bulkTargets(ctx, userID, settings.ChatID)
	if err != nil {
		return err
	}
	back := []InlineButton{h.backButton(settings.Locale, "cfg:section:results")}
	if len(targets) == 0 {
		return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("bulk.no_targets", settings.Locale)), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}

	rows := make([][]InlineButton, 0, len(bulkSettings())+1)
	for _, setting := range bulkSettings() {
		label := h.Texts.Get(bulkSettingKey(setting.kind), settings.Locale) + ": " + setting.value(settings)
		rows = append(rows, []InlineButton{button(label, "copy:ask:"+setting.kind)})
	}
	rows = append(rows, back)
	text := h.Texts.Get("bulk.title", settings.Locale, bold(escapeHTML(settings.Title)), len(targets))
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) bulkConfirm(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	action, payload, _ := strings.Cut(strings.TrimPrefix(data, "copy:"), ":")
	kind, reviewed, _ := strings.Cut(payload, ":")
	setting, ok := findBulkSetting(kind)
	if !ok || !settings.Active {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	targets, err := h.bulkTargets(ctx, common.UserID{Value: cb.From.ID}, settings.ChatID)
	if err != nil {
		return false, err
	}
	stamp, err := confirmationStamp(struct {
		User        int64
		Source      common.ChatID
		Kind, Value string
		Targets     []chat.ManagedChatSummary
	}{cb.From.ID, settings.ChatID, kind, setting.value(settings), targets})
	if err != nil {
		return false, err
	}
	if action == "do" && reviewed == stamp && len(targets) > 0 {
		return false, h.bulkApply(ctx, cb, target, settings, setting, targets)
	}
	var notice string
	if action == "do" {
		common.InvalidateNavigation(ctx)
		notice = h.Texts.Get("bulk.changed", settings.Locale) + "\n\n"
	}
	back := []InlineButton{h.backButton(settings.Locale, "copy:menu")}
	if len(targets) == 0 {
		return false, h.respond(ctx, target, managedScreenContext(target, settings, notice+h.Texts.Get("bulk.no_targets", settings.Locale)), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}

	names := make([]string, 0, len(targets))
	for _, t := range targets {
		names = append(names, "• "+escapeHTML(truncate(t.Title, 40)))
	}
	text := notice + h.Texts.Get("bulk.confirm", settings.Locale,
		bold(h.Texts.Get(bulkSettingKey(kind), settings.Locale)),
		bold(escapeHTML(setting.value(settings))),
		len(targets)) + "\n\n" + strings.Join(names, "\n")
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("bulk.apply", settings.Locale), "copy:do:"+kind+":"+stamp)},
		back,
	}}
	return false, h.respond(ctx, target, managedScreenContext(target, settings, text), &kb)
}

func (h *UpdateHandler) bulkApply(ctx context.Context, cb *CallbackQuery, screen replyTarget, settings chat.Settings, setting bulkSetting, targets []chat.ManagedChatSummary) error {
	kind := setting.kind
	applied, skipped := 0, 0
	for _, target := range targets {
		var changed bool
		err := chat.WithSettingsTransaction(ctx, h.Chats, target.ChatID, func(tx context.Context) error {
			current, err := h.Chats.Find(tx, target.ChatID)
			if err != nil {
				return err
			}
			if current == nil || !current.Active || current.Title != target.Title {
				return chat.ErrAccessDenied
			}
			next := *current
			setting.apply(settings, &next)
			changed = !reflect.DeepEqual(next, *current)
			if changed {
				_, err = h.Chats.Save(tx, next)
			}
			return err
		})
		if err != nil {
			loggerFrom(ctx, h.Log).Warn("bulk settings apply failed", "kind", kind)
			skipped++
			continue
		}
		if !changed {
			continue
		}
		applied++
		h.logAdminAction(ctx, target.ChatID, &cb.From, kind, setting.value(settings))
	}
	h.recordAdminAction("bulk_settings", kind)

	text := h.Texts.Get("bulk.applied", settings.Locale,
		bold(h.Texts.Get(bulkSettingKey(kind), settings.Locale)), applied)
	if skipped > 0 {
		text += "\n" + h.Texts.Get("bulk.skipped", settings.Locale, skipped)
	}
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(settings.Locale, "cfg:section:results")}}}
	return h.respond(ctx, screen, managedScreenContext(screen, settings, text), &kb)
}
