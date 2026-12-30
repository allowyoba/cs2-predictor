package telegram

import (
	"context"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func (h *UpdateHandler) menuTopic(ctx context.Context, userID common.UserID, action common.MenuAction) error {
	if action.ChatID == nil || *action.ChatID >= 0 || userID.Value <= 0 || action.TopicID == nil || *action.TopicID < 0 {
		return newValidationError("invalid topic")
	}
	chatID := common.ChatID{Value: *action.ChatID}
	if err := h.requirePermission(ctx, chatID, userID, chat.PermissionManageEvents); err != nil {
		return err
	}
	id, err := uuid.Parse(action.EventID)
	if err != nil {
		return newValidationError("invalid event")
	}
	eventID := common.EventID{Value: id}
	settings, err := h.changeEventTopic(ctx, chatID, eventID, *action.TopicID, &User{ID: userID.Value})
	if err != nil {
		return err
	}
	ctx = withCallbackScope(ctx, chatScope(chatID))
	return h.eventDetails(ctx, sendTarget(common.ChatID(userID), nil), settings, eventID, true)
}

// A stale keyboard must not bind an unrelated or removed tournament to a topic.
func (h *UpdateHandler) changeEventTopic(ctx context.Context, chatID common.ChatID, eventID common.EventID, topic int64, actor *User) (chat.Settings, error) {
	var settings chat.Settings
	var name string
	err := h.withActiveGroup(ctx, chatID, func(txCtx context.Context, current chat.Settings) error {
		settings = current
		event, err := h.subscribedEvent(txCtx, chatID, eventID)
		if err != nil {
			return err
		}
		name = event.Name
		if topic == 0 {
			return h.Chats.ClearEventTopic(txCtx, chatID, eventID)
		}
		return h.Chats.SaveEventTopic(txCtx, chat.EventTopic{ChatID: chatID, EventID: eventID, TopicID: topic})
	})
	if err == nil {
		h.logAdminAction(ctx, chatID, actor, "event_topic", name)
	}
	return settings, err
}
