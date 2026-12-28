package telegram

import (
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"strings"
	"testing"
)

func TestDashboardTopFiveAndPrivatePosition(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	h := UpdateHandler{Texts: texts}
	board := []scoring.UserStanding{}
	for i, name := range []string{"First", "Second", "Third", "Fourth", "Fifth", "Sixth", "Seventh"} {
		board = append(board, scoring.UserStanding{Rank: i + 1, UserID: common.UserID{Value: int64(i + 1)}, DisplayName: name, Predictions: 1})
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		for _, odds := range []bool{false, true} {
			for _, viewer := range []int64{0, 3, 7} {
				body := h.dashboardBoard(chat.Settings{Title: "A & B", Locale: locale}, board, common.UserID{Value: viewer}, odds)
				if !strings.Contains(body, "A &amp; B") || strings.Count(body, "Third") != 1 || !strings.Contains(body, "Fifth") || strings.Contains(body, "Sixth") || strings.Contains(body, "Seventh") != (viewer == 7) {
					t.Fatal("incorrect top five or viewer position")
				}
			}
		}
	}
}

func managementTap(cb *CallbackQuery) *CallbackQuery {
	if cb.Message.Chat.Type == "private" {
		return cb
	}
	tap := *cb
	message := *cb.Message
	data := chatScope(common.ChatID{Value: message.Chat.ID}).prefix() + *cb.Data
	message.Chat = Chat{ID: cb.From.ID, Type: "private"}
	tap.Message = &message
	tap.Data = &data
	return &tap
}

func TestManagementButtonsRejectedInGroup(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	id := common.ChatID{Value: -1}
	chats.settings[-1] = chat.Settings{ChatID: id, Locale: common.LocaleRU, Active: true}
	for _, data := range []string{"cfg:locale", "cfg:root", "ask:pick:0", "moderators:add", "admin:events"} {
		*calls = nil
		if err := h.handleCallback(t.Context(), &CallbackQuery{ID: "test", From: User{ID: 1}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}); err != nil {
			t.Fatal(err)
		}
		if privateCallbackAlert(t, *calls) != ru(t, "dashboard.private_admin") || chats.settings[-1].Locale != common.LocaleRU {
			t.Fatal("management exposed in group")
		}
	}
}

func managementNotice(t *testing.T, calls []map[string]any) string {
	t.Helper()
	var body string
	for _, c := range calls {
		if dest, ok := c["chat_id"].(float64); ok {
			if dest <= 0 {
				t.Fatal("management notice sent to group")
			}
			body = recordedText(c)
		}
	}
	return body
}
