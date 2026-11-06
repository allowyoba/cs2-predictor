package telegram

import (
	"context"

	"github.com/google/uuid"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

func (h *UpdateHandler) menuTopic(ctx context.Context, userID common.UserID, action common.MenuAction) error {
	if action.ChatID == nil || action.TopicID == nil || *action.TopicID < 0 {
		return newValidationError("invalid topic")
	}
	chatID := common.ChatID{Value: *action.ChatID}
	if err := h.requireManager(ctx, chatID, userID); err != nil {
		return err
	}
	id, err := uuid.Parse(action.EventID)
	if err != nil {
		return newValidationError("invalid event")
	}
	eventID := common.EventID{Value: id}
	if *action.TopicID == 0 {
		err = h.Chats.ClearEventTopic(ctx, chatID, eventID)
	} else {
		err = h.Chats.SaveEventTopic(ctx, chat.EventTopic{ChatID: chatID, EventID: eventID, TopicID: *action.TopicID})
	}
	if err != nil {
		return err
	}
	actor := User{ID: userID.Value}
	h.logAdminAction(ctx, chatID, &actor, "event_topic", h.eventNameOrID(ctx, eventID))
	settings, err := h.Chats.Find(ctx, chatID)
	if err != nil {
		return err
	}
	if settings == nil {
		return newValidationError("chat unavailable")
	}
	ctx = withCallbackScope(ctx, chatScope(chatID))
	return h.eventDetails(ctx, sendTarget(common.ChatID(userID), nil), *settings, eventID, true)
}
