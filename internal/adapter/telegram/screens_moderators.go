package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// The moderator management surface: the moderator list, a per-moderator
// card, the shared permission wizard (preset -> optional manual toggle ->
// confirm -> apply) used both to edit an existing moderator and to appoint a
// new one, participant picking, and one-time invitation links. See
// callbackdata.go for the payload grammar these screens and callbacks.go's
// routing both speak.

// participantPickPageSize caps how many recent-participant candidates show
// per page of the "👥 From participants" assignment screen.
const participantPickPageSize = 8

// participantWindow bounds "recent" for ChatParticipants — Telegram gives a
// bot no member list, so a moderator candidate is someone who has actually
// voted here lately, not everyone who ever has.
const participantWindow = 90 * 24 * time.Hour

// userLabel resolves a display name for userID from the shared user table,
// falling back to their numeric id when the bot has never seen them (or the
// lookup fails) — a best-effort label, same spirit as moderatorName.
func (h *UpdateHandler) userLabel(ctx context.Context, userID common.UserID) string {
	profile, err := h.Chats.UserProfile(ctx, userID)
	if err != nil || profile == nil || strings.TrimSpace(profile.DisplayName) == "" {
		return userID.String()
	}
	return profile.DisplayName
}

// permissionLabelKey composes a permission's i18n key at runtime, the same
// way historyKindKey does for admin-action kinds — kept as a named function
// (rather than an inline "moderators.perm."+string(p)) so the i18n parity
// test's static scanner doesn't mistake the literal prefix for a key of its
// own; see TestI18n_EveryPermissionHasALabel for the dedicated check this
// pattern needs instead.
func permissionLabelKey(p chat.Permission) string { return "moderators.perm." + string(p) }

// permissionListText renders perms as a bulleted, localized list in
// AllPermissions() order, or a "none granted" placeholder when empty.
func (h *UpdateHandler) permissionListText(perms []chat.Permission, locale common.LocaleCode) string {
	if len(perms) == 0 {
		return h.Texts.Get("moderators.none", locale)
	}
	var lines []string
	for _, p := range chat.AllPermissions() {
		if chat.HasPermission(perms, p) {
			lines = append(lines, "• "+h.Texts.Get(permissionLabelKey(p), locale))
		}
	}
	return strings.Join(lines, "\n")
}

func (h *UpdateHandler) moderatorsView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	mods, err := h.Chats.ListModerators(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	controls, err := h.visibleControls(ctx, target, settings.ChatID)
	if err != nil {
		return err
	}
	text := h.Texts.Get("moderators.title", settings.Locale)
	var rows [][]InlineButton
	if len(mods) == 0 {
		text += "\n\n" + h.Texts.Get("moderators.empty", settings.Locale)
	} else {
		var lines []string
		for _, mod := range mods {
			name := strings.TrimSpace(mod.DisplayName)
			if name == "" {
				name = "Telegram user " + mod.UserID.String()
			}
			handle := ""
			if mod.Username != "" {
				handle = " @" + escapeHTML(mod.Username)
			}
			lines = append(lines, "• "+bold(escapeHTML(name))+handle)
			if controls.admin {
				rows = append(rows, []InlineButton{button("👤 "+truncate(name, 30), cbModeratorCard(mod.UserID))})
			}
		}
		text += "\n\n" + strings.Join(lines, "\n")
	}
	if controls.admin {
		rows = append(rows, []InlineButton{button(h.Texts.Get("moderators.add", settings.Locale), "access:add")})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "cfg:section:access")})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) moderatorCardView(ctx context.Context, target replyTarget, settings chat.Settings, userID common.UserID) error {
	mods, err := h.Chats.ListModerators(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	var mod *chat.ModeratorInfo
	for i := range mods {
		if mods[i].UserID == userID {
			mod = &mods[i]
			break
		}
	}
	back := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(settings.Locale, "cfg:moderators")}}}
	if mod == nil {
		return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("moderators.empty", settings.Locale)), back)
	}
	name := strings.TrimSpace(mod.DisplayName)
	if name == "" {
		name = "Telegram user " + mod.UserID.String()
	}
	text := h.Texts.Get("moderators.card_title", settings.Locale, escapeHTML(name))
	if mod.Username != "" {
		text += " @" + escapeHTML(mod.Username)
	}
	text += "\n\n" + h.Texts.Get("moderators.card_permissions", settings.Locale) + "\n" + h.permissionListText(mod.Permissions, settings.Locale)
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.card_edit", settings.Locale), cbPermStart(permPurposeEditModerator, permWizardSubject(permPurposeEditModerator, userID)))},
		{button(h.Texts.Get("moderators.card_remove", settings.Locale), cbModeratorRemove(userID))},
		{h.backButton(settings.Locale, "cfg:moderators")},
	}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), kb)
}

func (h *UpdateHandler) assignMenuView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	text := h.Texts.Get("moderators.assign_title", settings.Locale)
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.assign_invite", settings.Locale), cbPermStart(permPurposeInvitation, ""))},
		{button(h.Texts.Get("moderators.assign_participants", settings.Locale), cbModeratorPick(0))},
		{h.backButton(settings.Locale, "cfg:moderators")},
	}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), kb)
}

// participantPickView lists recent, not-already-moderator participants as
// assignment candidates. h.Predictions == nil (only happens in tests that
// don't wire it up) degrades to an empty list rather than panicking.
func (h *UpdateHandler) participantPickView(ctx context.Context, target replyTarget, settings chat.Settings, page int) error {
	var candidates []common.UserID
	if h.Predictions != nil {
		ids, err := h.Predictions.ChatParticipants(ctx, settings.ChatID, h.Clock.Now().Add(-participantWindow))
		if err != nil {
			return err
		}
		candidates = ids
	}
	mods, err := h.Chats.ListModerators(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	existing := map[common.UserID]bool{}
	for _, m := range mods {
		existing[m.UserID] = true
	}
	var filtered []common.UserID
	for _, id := range candidates {
		if id.Value > 0 && !existing[id] {
			filtered = append(filtered, id)
		}
	}
	back := []InlineButton{h.backButton(settings.Locale, "access:add")}
	text := h.Texts.Get("moderators.pick_title", settings.Locale)
	if len(filtered) == 0 {
		text += "\n\n" + h.Texts.Get("moderators.pick_empty", settings.Locale)
		return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}
	totalPages := (len(filtered) + participantPickPageSize - 1) / participantPickPageSize
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}
	start := page * participantPickPageSize
	end := start + participantPickPageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	var rows [][]InlineButton
	for _, id := range filtered[start:end] {
		label := h.userLabel(ctx, id)
		subject := permWizardSubject(permPurposeAssignNew, id)
		if page > 0 {
			subject += "." + strconv.FormatInt(int64(page), 36)
		}
		rows = append(rows, []InlineButton{button("👤 "+truncate(label, 30), cbPermStart(permPurposeAssignNew, subject))})
	}
	counter := fmt.Sprintf("%d / %d", page+1, totalPages)
	if nav := paginationRow(page, totalPages, counter, func(p int) string { return cbModeratorPick(p) }); nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, back)
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

// permSubjectLabel resolves the human label shown on the wizard screens:
// empty for an invitation (no target user yet), otherwise the candidate's
// or existing moderator's display name.
func (h *UpdateHandler) permSubjectLabel(ctx context.Context, purpose permWizardPurpose, subject string) string {
	if purpose == permPurposeInvitation {
		return ""
	}
	userID, err := parseBase36UserID(subject)
	if err != nil {
		return subject
	}
	return h.userLabel(ctx, userID)
}

// permWizardBackTarget is where "← Back" on the preset/toggle screens goes:
// the moderator's own card when editing, otherwise the assignment menu.
func permWizardBackTarget(purpose permWizardPurpose, subject string) string {
	if purpose == permPurposeEditModerator {
		return "access:card:" + subject
	}
	if purpose == permPurposeAssignNew {
		_, page, _ := strings.Cut(subject, ".")
		n, _ := strconv.ParseUint(page, 36, 20)
		return cbModeratorPick(int(n))
	}
	return "access:add"
}

func (h *UpdateHandler) permPresetView(ctx context.Context, target replyTarget, settings chat.Settings, purpose permWizardPurpose, subject string) error {
	titleKey := "moderators.preset_title_invite"
	switch purpose {
	case permPurposeEditModerator:
		titleKey = "moderators.preset_title_edit"
	case permPurposeAssignNew:
		titleKey = "moderators.preset_title_assign"
	}
	var text string
	if purpose == permPurposeInvitation {
		text = h.Texts.Get(titleKey, settings.Locale)
	} else {
		text = h.Texts.Get(titleKey, settings.Locale, escapeHTML(h.permSubjectLabel(ctx, purpose, subject)))
	}
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.preset_full", settings.Locale), cbPermPreset(purpose, subject, "full"))},
		{button(h.Texts.Get("moderators.preset_content", settings.Locale), cbPermPreset(purpose, subject, "content"))},
		{button(h.Texts.Get("moderators.preset_stats", settings.Locale), cbPermPreset(purpose, subject, "stats"))},
		{button(h.Texts.Get("moderators.preset_manual", settings.Locale), cbPermPreset(purpose, subject, "manual"))},
		{h.backButton(settings.Locale, permWizardBackTarget(purpose, subject))},
	}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), kb)
}

func (h *UpdateHandler) permToggleView(ctx context.Context, target replyTarget, settings chat.Settings, purpose permWizardPurpose, subject string, mask int) error {
	text := h.Texts.Get("moderators.toggle_title", settings.Locale)
	var rows [][]InlineButton
	for i, p := range chat.AllPermissions() {
		mark := "⬜ "
		if mask&(1<<i) != 0 {
			mark = "✓ "
		}
		newMask := mask ^ (1 << i)
		rows = append(rows, []InlineButton{button(mark+h.Texts.Get(permissionLabelKey(p), settings.Locale), cbPermToggle(purpose, subject, newMask))})
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("moderators.toggle_done", settings.Locale), cbPermConfirm(purpose, subject, mask))})
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, cbPermStart(purpose, subject))})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) permConfirmView(ctx context.Context, target replyTarget, settings chat.Settings, purpose permWizardPurpose, subject string, mask int) error {
	perms := permsFromMask(mask)
	list := h.permissionListText(perms, settings.Locale)
	if len(perms) == 0 {
		list += h.Texts.Get("moderators.confirm_empty_warning", settings.Locale)
	}
	var text string
	switch purpose {
	case permPurposeEditModerator:
		text = h.Texts.Get("moderators.confirm_title_edit", settings.Locale, escapeHTML(h.permSubjectLabel(ctx, purpose, subject)), list)
	case permPurposeAssignNew:
		text = h.Texts.Get("moderators.confirm_title_assign", settings.Locale, escapeHTML(h.permSubjectLabel(ctx, purpose, subject)), list)
	default:
		text = h.Texts.Get("moderators.confirm_title_invite", settings.Locale, list)
	}
	apply := cbPermApply(purpose, subject, mask)
	if purpose == permPurposeInvitation {
		apply = invitationApplyData(mask, common.NewRequestID())
	}
	if purpose == permPurposeEditModerator {
		id, err := parseBase36UserID(subject)
		if err != nil {
			return err
		}
		current, err := h.Chats.ModeratorPermissions(ctx, settings.ChatID, id)
		if err != nil {
			return err
		}
		apply += ":" + strconv.FormatInt(int64(permMask(current)), 16)
	}
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.confirm_save", settings.Locale), apply)},
		{h.backButton(settings.Locale, cbPermToggle(purpose, subject, mask))},
	}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), kb)
}

func parseBase36UserID(s string) (common.UserID, error) {
	s, _, _ = strings.Cut(s, ".")
	id, err := strconv.ParseInt(s, 36, 64)
	if err != nil {
		return common.UserID{}, err
	}
	return common.UserID{Value: id}, nil
}

// applyEditPermissions saves a new permission set for an already-appointed
// moderator.
func (h *UpdateHandler) applyEditPermissions(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, subject string, perms []chat.Permission, expected int) (bool, error) {
	id, err := parseBase36UserID(subject)
	if err != nil {
		return false, err
	}
	if expected == permMask(perms) {
		return false, h.moderatorCardView(ctx, target, settings, id)
	}
	changed, err := h.changeModeratorIfCurrent(ctx, settings.ChatID, id, expected, func(tx context.Context) error {
		return h.Chats.SetModeratorPermissions(tx, settings.ChatID, id, perms)
	})
	if err != nil {
		return false, err
	}
	if !changed {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "moderator_permissions_changed", h.userLabel(ctx, id))
	if err := h.toast(ctx, cb.ID, h.Texts.Get("moderators.permissions_saved", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.moderatorCardView(ctx, target, settings, id)
}

// applyAssignNew appoints a brand-new moderator picked from the participant
// list, with the permission set chosen in the wizard.
func (h *UpdateHandler) applyAssignNew(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, subject string, perms []chat.Permission) (bool, error) {
	userID, err := parseBase36UserID(subject)
	if err != nil {
		return false, newValidationError("invalid user id")
	}
	if h.Predictions == nil {
		return false, chat.ErrAccessDenied
	}
	candidates, err := h.Predictions.ChatParticipants(ctx, settings.ChatID, h.Clock.Now().Add(-participantWindow))
	if err != nil {
		return false, err
	}
	if !slices.Contains(candidates, userID) {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	if err := guardGroupMember(h, ctx, settings.ChatID, userID); err != nil {
		return false, err
	}
	displayName := userID.String()
	username := ""
	if profile, _ := h.Chats.UserProfile(ctx, userID); profile != nil {
		username = profile.Username
		if strings.TrimSpace(profile.DisplayName) != "" {
			displayName = profile.DisplayName
		}
	}
	actor := common.UserID{Value: cb.From.ID}
	m := chat.Moderator{ChatID: settings.ChatID, UserID: userID, AppointedBy: actor, Username: username, DisplayName: displayName, Permissions: perms}
	added := false
	err = h.withActiveGroup(ctx, settings.ChatID, func(tx context.Context, s chat.Settings) error {
		exists, err := h.Chats.IsModerator(tx, s.ChatID, userID)
		if err != nil || exists {
			return err
		}
		added = true
		return h.Chats.AddModerator(tx, m)
	})
	if err != nil {
		return false, err
	}
	if !added {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "moderator_added", displayName)
	if err := h.toast(ctx, cb.ID, h.Texts.Get("moderators.assigned", settings.Locale, displayName)); err != nil {
		return false, err
	}
	return true, h.moderatorsView(ctx, target, settings)
}

// generateInvitationToken returns a 16-hex-character (64-bit) random token
// — short enough to fit comfortably in callback_data alongside its scope
// and command prefixes, while being infeasible to guess.
func generateInvitationToken() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func (h *UpdateHandler) invitationDeepLink(token string) string {
	if h.BotUsername == "" {
		return ""
	}
	return "https://t.me/" + h.BotUsername + "?start=" + invitationDeepLinkPrefix + token
}

func invitationApplyData(mask int, request common.RequestID) string {
	return "access:i:" + strconv.FormatInt(int64(mask), 16) + ":" + request.String()
}

func routeCreateInvitation(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	raw, key, _ := strings.Cut(strings.TrimPrefix(data, "access:i:"), ":")
	mask, ok := parsePermMask(raw)
	request, err := common.ParseRequestID(key)
	if !ok || err != nil || request == (common.RequestID{}) || h.Invitations == nil || h.BotUsername == "" {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	perms := permsFromMask(mask)
	token, err := generateInvitationToken()
	if err != nil {
		return false, err
	}
	now := h.Clock.Now()
	inv := chat.ModeratorInvitation{
		Token: token, ChatID: settings.ChatID, Permissions: perms,
		CreatedBy: common.UserID{Value: cb.From.ID}, CreatedAt: now, ExpiresAt: now.Add(chat.ModeratorInvitationTTL),
	}
	saved, created, err := h.Invitations.CreateInvitation(ctx, request, inv)
	if err != nil {
		return false, err
	}
	if saved == nil || saved.Status(now) != chat.InvitationPending || permMask(saved.Permissions) != mask {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	if created {
		h.logAdminAction(ctx, settings.ChatID, &cb.From, "invitation_created", "")
	}
	return false, h.invitationCreatedView(promptPresentation(ctx, cb), target, settings, *saved)
}

func (h *UpdateHandler) invitationCreatedView(ctx context.Context, target replyTarget, settings chat.Settings, inv chat.ModeratorInvitation) error {
	loc := chatZone(settings)
	expires := inv.ExpiresAt.In(loc).Format("02.01.2006 15:04")
	link := h.invitationDeepLink(inv.Token)
	text := h.Texts.Get("moderators.invite_created_title", settings.Locale, expires, link)
	text += "\n\n" + h.Texts.Get("moderators.invite_permissions_label", settings.Locale) + "\n" + h.permissionListText(inv.Permissions, settings.Locale)
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.invite_revoke", settings.Locale), cbInvitationRevokeAsk(inv.Token))},
		{h.backButton(settings.Locale, "cfg:moderators")},
	}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), kb)
}

func (h *UpdateHandler) invitationRevokeAskView(ctx context.Context, target replyTarget, settings chat.Settings, token string) error {
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("moderators.invite_revoke", settings.Locale), cbInvitationRevokeDo(token))},
		{h.backButton(settings.Locale, "cfg:moderators")},
	}}
	return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("moderators.invite_revoke_question", settings.Locale)), kb)
}

// --- invitation accept flow (private chat, no managed-chat authorization) ---

// invitationDeepLinkPrefix is the "/start invite_<token>" payload generated
// by invitationDeepLink.
const invitationDeepLinkPrefix = "invite_"

func parseInvitationDeepLink(text string) (string, bool) {
	payload := strings.TrimSpace(strings.TrimPrefix(text, "/start "))
	if !strings.HasPrefix(payload, invitationDeepLinkPrefix) {
		return "", false
	}
	token := strings.TrimPrefix(payload, invitationDeepLinkPrefix)
	if token == "" {
		return "", false
	}
	return token, true
}

// invitationStatusMessage maps a non-pending invitation status to its
// explanatory text; ok is false for InvitationPending, which has nothing to
// report on its own.
func (h *UpdateHandler) invitationStatusMessage(status chat.InvitationStatus, locale common.LocaleCode) (string, bool) {
	switch status {
	case chat.InvitationUsed:
		return h.Texts.Get("invite.used", locale), true
	case chat.InvitationRevoked:
		return h.Texts.Get("invite.revoked", locale), true
	case chat.InvitationExpired:
		return h.Texts.Get("invite.expired", locale), true
	default:
		return "", false
	}
}

// Preview and acceptance both require current membership and a current administrator.
func (h *UpdateHandler) pendingInvitation(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, token string) (*chat.ModeratorInvitation, string, error) {
	var inv *chat.ModeratorInvitation
	var err error
	if h.Invitations != nil {
		inv, err = h.Invitations.Invitation(ctx, token)
		if err != nil {
			return nil, "", err
		}
	}
	if inv == nil {
		common.InvalidateNavigation(ctx)
		return nil, "", h.personalMenuNotice(ctx, target, locale, h.Texts.Get("invite.not_found", locale))
	}
	if message, done := h.invitationStatusMessage(inv.Status(h.Clock.Now()), locale); done {
		common.InvalidateNavigation(ctx)
		return nil, "", h.personalMenuNotice(ctx, target, locale, message)
	}
	group, err := h.readableGroup(ctx, inv.ChatID, user)
	if err != nil {
		return nil, "", err
	}
	if group == nil {
		common.DenyNavigation(ctx)
		return nil, "", h.personalMenuNotice(ctx, target, locale, h.Texts.Get("invite.not_member", locale))
	}
	admin, err := h.Authorization.IsTelegramAdmin(ctx, inv.ChatID, inv.CreatedBy)
	if err != nil {
		return nil, "", err
	}
	if !admin {
		common.DenyNavigation(ctx)
		return nil, "", h.personalMenuNotice(ctx, target, locale, h.Texts.Get("invite.not_found", locale))
	}
	title := strings.TrimSpace(group.Title)
	if title == "" {
		title = group.ChatID.String()
	}
	return inv, title, nil
}

func (h *UpdateHandler) openInvitationAccept(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, token string) error {
	inv, title, err := h.pendingInvitation(ctx, target, userID, locale, token)
	if err != nil || inv == nil {
		return err
	}
	text := h.Texts.Get("invite.accept_title", locale, escapeHTML(title), h.permissionListText(inv.Permissions, locale))
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("invite.accept_button", locale), cbInvitationAccept(token))},
		{button(h.Texts.Get("invite.decline_button", locale), cbInvitationDecline(token))},
	}}
	return h.respond(ctx, target, text, &kb)
}

func (h *UpdateHandler) acceptInvitation(ctx context.Context, cb *CallbackQuery, target replyTarget, userID common.UserID, locale common.LocaleCode, token string) error {
	inv, title, err := h.pendingInvitation(ctx, target, userID, locale, token)
	if err != nil || inv == nil {
		return err
	}
	moderator := chat.Moderator{ChatID: inv.ChatID, UserID: userID, AppointedBy: inv.CreatedBy, DisplayName: cb.From.DisplayName(), Permissions: inv.Permissions}
	if cb.From.Username != nil {
		moderator.Username = *cb.From.Username
	}
	var applied bool
	err = chat.WithSettingsTransaction(ctx, h.Chats, inv.ChatID, func(tx context.Context) error {
		group, err := h.Chats.Find(tx, inv.ChatID)
		if err != nil {
			return err
		}
		if group == nil || !group.Active {
			return chat.ErrAccessDenied
		}
		exists, err := h.Chats.IsModerator(tx, inv.ChatID, userID)
		if err != nil || exists {
			return err
		}
		applied, err = h.Invitations.UseInvitation(tx, token, userID, h.Clock.Now())
		if err != nil || !applied {
			return err
		}
		return h.Chats.AddModerator(tx, moderator)
	})
	if err != nil {
		return err
	}
	if !applied {
		common.InvalidateNavigation(ctx)
		return h.personalMenuNotice(ctx, target, locale, h.Texts.Get("invite.not_found", locale))
	}
	h.logAdminAction(ctx, inv.ChatID, &cb.From, "invitation_accepted", moderator.DisplayName)
	h.logAdminAction(ctx, inv.ChatID, &cb.From, "moderator_added", moderator.DisplayName)
	return h.respond(ctx, target, h.Texts.Get("invite.accepted", locale, escapeHTML(title)), nil)
}

func (h *UpdateHandler) changeModeratorIfCurrent(ctx context.Context, group common.ChatID, user common.UserID, expected int, apply func(context.Context) error) (bool, error) {
	changed := false
	err := h.withActiveGroup(ctx, group, func(tx context.Context, s chat.Settings) error {
		exists, err := h.Chats.IsModerator(tx, s.ChatID, user)
		if err != nil || !exists {
			return err
		}
		current, err := h.Chats.ModeratorPermissions(tx, s.ChatID, user)
		if err != nil || permMask(current) != expected {
			return err
		}
		changed = true
		return apply(tx)
	})
	return changed, err
}
