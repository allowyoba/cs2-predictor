package telegram

import (
	"context"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

const adminAccessQueueSize = 10
const adminAccessPagePrefix = "ops:access:next:"

func (h *UpdateHandler) miniAppAccessQueue(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, cursor string) error {
	if !h.isRootTeamMatchOperator(userID) {
		return h.refuse(ctx, target, locale, "admin:open")
	}
	back := []InlineButton{h.backButton(locale, "ops:home")}
	repo, ok := h.miniAppAccessRepo()
	if !ok {
		return h.respond(ctx, target, h.Texts.Get("miniapp.unavailable", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}
	after, err := parseAdminAccessCursor(cursor)
	if err != nil {
		return err
	}
	requests, err := repo.PendingMiniAppRequests(ctx, after, adminAccessQueueSize+1)
	if err != nil {
		return err
	}
	text := bold(h.Texts.Get("admin.access_queue", locale))
	more := len(requests) > adminAccessQueueSize
	if more {
		requests = requests[:adminAccessQueueSize]
	}
	if len(requests) == 0 {
		text += "\n\n" + h.Texts.Get("admin.access_empty", locale)
	}
	actionSuffix := ""
	if after != nil {
		actionSuffix = ":" + cursor
	}
	ids := make([]common.UserID, 0, len(requests))
	for _, request := range requests {
		ids = append(ids, request.UserID)
	}
	profiles, err := h.Chats.UserProfiles(ctx, ids)
	if err != nil {
		return err
	}
	rows := make([][]InlineButton, 0, len(requests)+1)
	for _, request := range requests {
		id := request.UserID.String()
		name := accessRequestLabel(profiles[request.UserID].DisplayName, id)
		rows = append(rows, []InlineButton{button(name, "ops:access:view:"+id+actionSuffix)})
	}
	var pages []InlineButton
	if after != nil {
		pages = append(pages, button(h.Texts.Get("admin.access_first", locale), "ops:access"))
	}
	if more {
		last := requests[len(requests)-1]
		next := adminAccessPagePrefix + strconv.FormatInt(last.RequestedAt.UnixMicro(), 36) + ":" + strconv.FormatInt(last.UserID.Value, 36)
		pages = append(pages, button(h.Texts.Get("admin.access_next", locale), next))
	}
	if len(pages) > 0 {
		rows = append(rows, pages)
	}
	rows = append(rows, back)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func accessRequestLabel(name, id string) string {
	if name == "" || name == id {
		return id
	}
	return truncate(name, 32) + " · " + id
}

func parseAdminAccessCursor(cursor string) (*chat.MiniAppRequestCursor, error) {
	if cursor == "" {
		return nil, nil
	}
	timestamp, user, ok := strings.Cut(cursor, ":")
	micros, timestampErr := strconv.ParseInt(timestamp, 36, 64)
	id, userErr := strconv.ParseInt(user, 36, 64)
	if !ok || timestampErr != nil || userErr != nil || id <= 0 {
		return nil, newValidationError("invalid mini app request cursor")
	}
	return &chat.MiniAppRequestCursor{RequestedAt: time.UnixMicro(micros), UserID: common.UserID{Value: id}}, nil
}

func (h *UpdateHandler) miniAppAccessRequest(ctx context.Context, target replyTarget, operator common.UserID, locale common.LocaleCode, raw string) error {
	if !h.isRootTeamMatchOperator(operator) {
		return h.refuse(ctx, target, locale, "admin:open")
	}
	subjectID, cursor, _ := strings.Cut(raw, ":")
	if _, err := parseAdminAccessCursor(cursor); err != nil {
		return err
	}
	id, err := strconv.ParseInt(subjectID, 10, 64)
	if err != nil || id <= 0 {
		return newValidationError("invalid mini app request")
	}
	repo, ok := h.miniAppAccessRepo()
	if !ok {
		return h.miniAppAccessQueue(ctx, target, operator, locale, cursor)
	}
	subject := common.UserID{Value: id}
	request, err := repo.MiniAppAccess(ctx, subject)
	if err != nil {
		return err
	}
	backData := "ops:access"
	if cursor != "" {
		backData = adminAccessPagePrefix + cursor
	}
	back := []InlineButton{h.backButton(locale, backData)}
	if request == nil || request.Status != chat.MiniAppPending {
		return h.respond(ctx, target, h.Texts.Get("admin.access_resolved", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}
	profile, err := h.Chats.UserProfile(ctx, subject)
	if err != nil {
		return err
	}
	name := subjectID
	if profile != nil {
		name = accessRequestLabel(profile.DisplayName, subjectID)
	}
	text := h.Texts.Get("admin.access_review", locale, escapeHTML(name), request.RequestedAt.UTC().Format("2006-01-02 15:04"))
	grant := button(h.Texts.Get("admin.miniapp_grant", locale), "ops:access:grant:"+raw)
	grant.Style = "success"
	deny := button(h.Texts.Get("admin.miniapp_deny", locale), "ops:access:deny:"+raw)
	deny.Style = "danger"
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: [][]InlineButton{{grant, deny}, back}})
}

func (h *UpdateHandler) decideMiniAppAccessFromQueue(ctx context.Context, cb *CallbackQuery, target replyTarget, operator common.UserID,
	locale common.LocaleCode, raw string, status chat.MiniAppStatus) error {
	subjectID, cursor, _ := strings.Cut(raw, ":")
	if _, err := parseAdminAccessCursor(cursor); err != nil {
		return err
	}
	if err := h.decideMiniAppAccess(ctx, cb, operator, locale, subjectID, status); err != nil {
		return err
	}
	return h.miniAppAccessQueue(ctx, target, operator, locale, cursor)
}
