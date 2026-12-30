package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"cybersport-predictor/internal/platform/common"
)

type presentationKey struct{}
type presentation struct {
	locale       common.LocaleCode
	chatID       int64
	userID       int64
	callbackID   string
	ephemeralID  *int64
	keepOriginal bool
	menu         *common.MenuView
	managedChat  *common.ChatID
}

// Each request owns its surface; concurrent Telegram updates keep the live client.
func (h *UpdateHandler) Menu(ctx context.Context, userID common.UserID, locale common.LocaleCode, action common.MenuAction) (common.MenuView, error) {
	view := common.MenuView{Messages: []json.RawMessage{}}
	ctx = context.WithValue(ctx, presentationKey{}, &presentation{chatID: userID.Value, userID: userID.Value, menu: &view, locale: locale})
	user := menuActor(userID, locale, action)
	ctx = h.Authorization.WithMenuMembership(ctx, userID)
	ctx, err := h.menuGroupContext(ctx, userID, action)
	if err != nil {
		return view, err
	}
	target := sendTarget(common.ChatID(userID), nil)
	switch {
	case action.TopicID != nil:
		err = h.menuTopic(ctx, userID, action)
	case strings.HasPrefix(action.Callback, "fav:"):
		if action.Search != "" && !strings.HasPrefix(action.Callback, "fav:list:m:") {
			return view, common.ErrInvalidMenuAction
		}
		err = h.favoritesScreen(ctx, target, userID, locale, action.Callback, strings.TrimSpace(action.Search))
	case strings.HasPrefix(action.Callback, "cup:"):
		err = h.seasonScreen(ctx, target, userID, locale, action.Callback)
	case isDuelRoute(action.Callback):
		err = h.duelScreen(ctx, target, userID, locale, action.Callback)
	case action.Callback == "admin:open":
		err = h.adminHub(ctx, target, userID, locale)
	case action.Callback != "":
		cb := CallbackQuery{ID: "miniapp", From: user, Message: &Message{MessageID: -1, Chat: Chat{ID: userID.Value, Type: "private"}}, Data: &action.Callback}
		err = h.handlePrivateCallback(ctx, &cb)
	case action.Text != "":
		msg := Message{MessageID: -1, Chat: Chat{ID: userID.Value, Type: "private"}, From: &user, Text: &action.Text}
		if action.Prompt != "" {
			prompt := stripHTML(action.Prompt)
			msg.ReplyToMessage = &Message{Text: &prompt}
		}
		err = h.handlePrivateMessage(ctx, &msg)
	default:
		err = h.startLanding(ctx, target, userID, locale)
	}
	var invalid *validationError
	if errors.As(err, &invalid) {
		return view, common.ErrInvalidMenuAction
	}
	return view, err
}

func (h *UpdateHandler) menuGroupContext(ctx context.Context, userID common.UserID, action common.MenuAction) (context.Context, error) {
	if action.ChatID != nil && action.TopicID == nil {
		id := common.ChatID{Value: *action.ChatID}
		if _, err := h.managedGroup(ctx, id, userID); err != nil {
			return ctx, err
		}
		surfaceFrom(ctx).managedChat = &id
		ctx = withCallbackScope(ctx, chatScope(id))
	}
	return ctx, nil
}

func menuActor(userID common.UserID, locale common.LocaleCode, action common.MenuAction) User {
	user := User{ID: userID.Value, FirstName: userID.String(), Username: action.ActorUsername}
	if action.ActorName != "" {
		user.FirstName = action.ActorName
	}
	language := locale.Language()
	user.LanguageCode = &language
	return user
}

func surfaceFrom(ctx context.Context) *presentation {
	p, _ := ctx.Value(presentationKey{}).(*presentation)
	return p
}

// presentCall captures only the current person's UI, never another recipient's message.
func presentCall(ctx context.Context, method string, payload any) (string, any, json.RawMessage, bool, error) {
	p := surfaceFrom(ctx)
	if p == nil {
		return method, payload, nil, false, nil
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return method, payload, nil, false, nil
	}
	if p.menu != nil && method == "answerCallbackQuery" {
		raw, err := json.Marshal(m)
		p.menu.Messages = append(p.menu.Messages, raw)
		return method, payload, json.RawMessage(`true`), true, err
	}
	if chatIDFromPayload(payload) != p.chatID {
		return method, payload, nil, false, nil
	}
	if method != "sendMessage" && method != "editMessageText" && method != "sendRichMessage" && method != "deleteMessage" && method != "editMessageReplyMarkup" {
		return method, payload, nil, false, nil
	}
	copyPayload := make(map[string]any, len(m)+2)
	for k, v := range m {
		copyPayload[k] = v
	}
	if p.menu != nil {
		addMenuNavigation(ctx, copyPayload)
		raw, err := json.Marshal(copyPayload)
		if method != "deleteMessage" {
			p.menu.Messages = append(p.menu.Messages, raw)
		}
		return method, payload, json.RawMessage(`{"message_id":-1}`), true, err
	}
	return ephemeralCall(p, method, copyPayload)
}

func addMenuNavigation(ctx context.Context, payload map[string]any) {
	if keyboard, ok := payload["reply_markup"].(InlineKeyboard); ok {
		if data := keyboard.menuBack(); data != "" {
			payload["back_callback"] = data
		}
	}
	if scope := callbackScopeFrom(ctx); scope.chatID != nil {
		payload["chat_context"] = scope.chatID.Value
	}
}

// Only a renderer's explicit return action can be used for system Back.
func (kb InlineKeyboard) menuBack() string {
	if len(kb.InlineKeyboard) == 0 {
		return ""
	}
	last := kb.InlineKeyboard[len(kb.InlineKeyboard)-1]
	if len(last) != 1 || !last[0].back || last[0].CallbackData == nil {
		return ""
	}
	return *last[0].CallbackData
}

func ephemeralCall(p *presentation, method string, payload map[string]any) (string, any, json.RawMessage, bool, error) {
	delete(payload, "message_id")
	if method == "deleteMessage" {
		if p.ephemeralID == nil {
			return method, payload, json.RawMessage(`true`), true, nil
		}
		method = "deleteEphemeralMessage"
	}
	if p.ephemeralID != nil && (strings.HasPrefix(method, "edit") || method == "deleteEphemeralMessage") {
		switch method {
		case "editMessageReplyMarkup":
			method = "editEphemeralMessageReplyMarkup"
		case "editMessageText":
			method = "editEphemeralMessageText"
		}
		payload["receiver_user_id"], payload["ephemeral_message_id"] = p.userID, *p.ephemeralID
		return method, payload, nil, false, nil
	}
	if strings.HasPrefix(method, "edit") {
		method = "sendMessage"
		if _, ok := payload["rich_message"]; ok {
			method = "sendRichMessage"
		}
	}
	params := map[string]any{"receiver_user_id": p.userID}
	if p.callbackID != "" {
		params["callback_query_id"] = p.callbackID
		params["replace_callback_query_message"] = p.ephemeralID == nil && !p.keepOriginal
	}
	payload["ephemeral_message_parameters"] = params
	if p.ephemeralID != nil {
		payload["reply_parameters"] = map[string]any{"ephemeral_message_id": *p.ephemeralID}
	}
	return method, payload, nil, false, nil
}

func photoSurfaceFields(ctx context.Context, chatID int64) map[string]any {
	p := surfaceFrom(ctx)
	if p == nil || p.menu != nil || p.chatID != chatID {
		return nil
	}
	fields := map[string]any{"ephemeral_message_parameters": map[string]any{"receiver_user_id": p.userID}}
	params := fields["ephemeral_message_parameters"].(map[string]any)
	if p.callbackID != "" {
		params["callback_query_id"] = p.callbackID
	}
	if p.ephemeralID != nil {
		fields["reply_parameters"] = map[string]any{"ephemeral_message_id": *p.ephemeralID}
	}
	return fields
}

func promptPresentation(ctx context.Context, cb *CallbackQuery) context.Context {
	if surfaceFrom(ctx) != nil || cb == nil || cb.Message == nil || cb.Message.Chat.Type == "private" {
		return ctx
	}
	return context.WithValue(ctx, presentationKey{}, &presentation{chatID: cb.Message.Chat.ID, userID: cb.From.ID, callbackID: cb.ID, ephemeralID: cb.Message.EphemeralMessageID})
}
