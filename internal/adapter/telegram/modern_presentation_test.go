package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestPollCardsDefaultToPhotoAndHiddenResultsAreOptIn(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "enabled"}[on], func(t *testing.T) {
			ctx := context.Background()
			chats := newFakeChats()
			id := common.ChatID{Value: -100}
			if on {
				for _, kind := range []common.ChatNotificationKind{common.ChatHidePollResults, common.ChatPollMedia} {
					if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(kind), kind == common.ChatHidePollResults); err != nil {
						t.Fatal(err)
					}
				}
			}
			gateway := &PollGateway{chats: chats, MediaBaseURL: "https://example.org/app/?test=1"}
			matchID := common.NewMatchID()
			payload := map[string]any{}
			if err := gateway.pollOptions(ctx, prediction.Poll{ChatID: id, MatchID: matchID}, payload); err != nil {
				t.Fatal(err)
			}
			if (payload["hide_results_until_closes"] == true) != on {
				t.Fatalf("hidden results: %v", payload)
			}
			media, exists := payload["media"]
			if exists == on {
				t.Fatalf("media: %v", payload)
			}
			if exists {
				if got := media.(map[string]any)["media"]; got != "https://example.org/api/miniapp/v1/matches/"+matchID.Value.String()+"/card?tz=Europe%2FMoscow&v=7" {
					t.Fatalf("media URL %v", got)
				}
			}
		})
	}
}

func TestEphemeralPresentationNeverEditsPublicResult(t *testing.T) {
	ctx := context.WithValue(context.Background(), presentationKey{}, &presentation{chatID: -1, userID: 42, callbackID: "click"})
	method, payload, _, handled, err := presentCall(ctx, "editMessageText", map[string]any{"chat_id": int64(-1), "message_id": int64(10), "text": "mine"})
	if err != nil || handled || method != "sendMessage" {
		t.Fatalf("method=%s handled=%v err=%v", method, handled, err)
	}
	m := payload.(map[string]any)
	if _, exists := m["message_id"]; exists {
		t.Fatal("public message must not be edited")
	}
	params := m["ephemeral_message_parameters"].(map[string]any)
	if params["receiver_user_id"] != int64(42) || params["callback_query_id"] != "click" || params["replace_callback_query_message"] != true {
		t.Fatalf("private parameters: %v", params)
	}
	ephemeralID := int64(25)
	surfaceFrom(ctx).ephemeralID = &ephemeralID
	method, payload, _, _, err = presentCall(ctx, "editMessageText", map[string]any{"chat_id": int64(-1), "message_id": int64(0), "text": "next"})
	if err != nil || method != "editEphemeralMessageText" || payload.(map[string]any)["ephemeral_message_id"] != ephemeralID {
		t.Fatalf("ephemeral edit: %s %v %v", method, payload, err)
	}
}

func TestMiniAppMenuReusesPermissionsWithoutSendingScreens(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := context.Background()
	actor := common.UserID{Value: 42}
	id := common.ChatID{Value: -100}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Locale: common.LocaleRU, Active: true, Timezone: chat.DefaultTimezone, Title: "Group"}); err != nil {
		t.Fatal(err)
	}
	view, err := h.Menu(ctx, actor, common.LocaleRU, common.MenuAction{})
	if err != nil || len(view.Messages) == 0 {
		t.Fatalf("menu=%+v err=%v", view, err)
	}
	if len(*calls) != 0 {
		t.Fatalf("menu screens leaked to Telegram: %v", *calls)
	}
	_, err = h.Menu(ctx, actor, common.LocaleRU, common.MenuAction{ChatID: &id.Value, Callback: "cfg:root"})
	if !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatalf("unprivileged app user must be denied: %v", err)
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	view, err = h.Menu(ctx, actor, common.LocaleRU, common.MenuAction{Callback: cbManageOpen(id)})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(view)
	if !strings.Contains(string(encoded), "Group") || len(*calls) != 0 {
		t.Fatalf("managed menu must stay in app: %s calls=%v", encoded, *calls)
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	_, err = h.Menu(ctx, actor, common.LocaleRU, common.MenuAction{ChatID: &id.Value, Text: "UTC"})
	if !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatalf("rights must be checked again after revocation: %v", err)
	}
}

func TestDisabledButtonHasExactlyOneAction(t *testing.T) {
	b := disabledButton("Current page")
	if b.Disabled == nil || b.CallbackData != nil || b.URL != nil || b.WebApp != nil {
		t.Fatalf("invalid disabled button: %+v", b)
	}
}
