package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type menuTestStore struct {
	tracked   []chat.MenuMessage
	forgotten []chat.MenuMessage
}

func (s *menuTestStore) TrackMenu(_ context.Context, m chat.MenuMessage) error {
	s.tracked = append(s.tracked, m)
	return nil
}
func (*menuTestStore) TouchMenu(context.Context, common.ChatID, int64, time.Time) error { return nil }
func (*menuTestStore) StaleMenus(context.Context, time.Time, time.Time, int) ([]chat.MenuMessage, error) {
	return nil, nil
}
func (*menuTestStore) DeferMenuCleanup(context.Context, chat.MenuMessage, time.Time) error {
	return nil
}
func (s *menuTestStore) ForgetMenu(_ context.Context, m chat.MenuMessage) error {
	s.forgotten = append(s.forgotten, m)
	return nil
}

func TestMenuCleanupDeletesWithinWindowAndClosesAfterDowntime(t *testing.T) {
	for _, age := range []time.Duration{47*time.Hour + time.Minute, 49 * time.Hour} {
		t.Run(age.String(), func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, _ := newTestHandler(t, server)
			now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
			store := &menuTestStore{}
			cleanup := &MenuCleanup{Store: store, Client: h.Client, Texts: h.Texts, Clock: common.FixedClock(now)}
			m := chat.MenuMessage{ChatID: common.ChatID{Value: -100}, MessageID: 42, Locale: common.LocaleRU, CreatedAt: now.Add(-age)}
			if err := cleanup.close(context.Background(), m); err != nil {
				t.Fatal(err)
			}
			method := "deleteMessage"
			if age >= 48*time.Hour {
				method = "editMessageText"
			}
			if len(*calls) != 1 || (*calls)[0]["__method"] != method || len(store.forgotten) != 1 {
				t.Fatalf("unexpected cleanup: %+v, %+v", *calls, store.forgotten)
			}
		})
	}
}

func TestMenuTrackingIncludesPrivateMenusAndExcludesMessagesWithoutMenus(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	settings := targetTestChat(t, h, chats, common.ChatID{Value: -100})
	store := &menuTestStore{}
	h.MenuMessages = store
	keyboard := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button("Menu", "admin:events")}}}
	if err := h.send(context.Background(), settings.ChatID, "Menu", keyboard, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.send(context.Background(), common.ChatID{Value: 7}, "Menu", keyboard, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.send(context.Background(), settings.ChatID, "Notice", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(store.tracked) != 2 || store.tracked[0].ChatID != settings.ChatID || store.tracked[1].ChatID.Value != 7 {
		t.Fatalf("tracked %+v", store.tracked)
	}
}

func TestMatchResultsRespectChatLimitAndSplitAllRows(t *testing.T) {
	for _, size := range []int{0, 5, 10, 15, -1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, chats := newTestHandler(t, server)
			settings := targetTestChat(t, h, chats, common.ChatID{Value: -100})
			settings.ResultLeaderboardSize = size
			if _, err := chats.Save(context.Background(), settings); err != nil {
				t.Fatal(err)
			}
			n := common.MatchResultNotification{ChatID: -100, EventID: common.NewEventID().Value.String(), FirstTeam: "A", SecondTeam: "B", Score: "2:1", EventName: "Cup"}
			for i := 1; i <= 80; i++ {
				n.Standings = append(n.Standings, common.StandingNotification{Rank: i, DisplayName: fmt.Sprintf("participant%03d", i), Points: 100})
			}
			raw, err := json.Marshal(n)
			if err != nil {
				t.Fatal(err)
			}
			p := NewMatchResultPublisher(h.Client, chats, h.Texts, "testbot")
			if err := p.Publish(context.Background(), common.OutboxMessage{Payload: string(raw)}); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, call := range *calls {
				text := recordedText(call)
				count += strings.Count(text, "participant")
				if call["__method"] != "sendRichMessage" && len(text) > 3500 {
					t.Fatalf("oversized chunk: %d", len(text))
				}
			}
			want := size
			if size == 0 {
				want = 5
			}
			if size == -1 {
				want = 80
			}
			if count != want {
				t.Fatalf("got %d rows, want %d", count, want)
			}
			if (*calls)[0]["__method"] != "sendRichMessage" {
				t.Fatal("standings need a native rich table")
			}
			if _, ok := (*calls)[len(*calls)-1]["reply_markup"]; !ok {
				t.Fatal("last chunk needs full-table navigation")
			}
		})
	}
}

func TestUnavailableGroupIsRetiredButPermissionsErrorsAreRetryable(t *testing.T) {
	for _, description := range []string{"Bad Request: chat not found", "Forbidden: bot was kicked from the supergroup chat", "Forbidden: not enough rights to send text messages"} {
		t.Run(description, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(403)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 403, "description": description})
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			settings := targetTestChat(t, h, chats, common.ChatID{Value: -100})
			err := sendToChat(context.Background(), h.Client, chats, map[string]any{"chat_id": settings.ChatID.Value, "text": "result"})
			var discarded *common.DiscardedError
			permanent := !strings.Contains(description, "not enough rights")
			if errors.As(err, &discarded) != permanent {
				t.Fatalf("unexpected outcome %v", err)
			}
			saved, findErr := chats.Find(context.Background(), settings.ChatID)
			if findErr != nil {
				t.Fatal(findErr)
			}
			if saved.Active == permanent {
				t.Fatalf("unexpected active flag: %v", saved.Active)
			}
		})
	}
}

func TestUnfollowButtonsKeepManagedChatScopeWithinTelegramLimit(t *testing.T) {
	id := common.NewTeamID().Value.String()
	scope := chatScope(common.ChatID{Value: -1001234567890})
	for _, data := range []string{"fl:-:T:" + compactUUIDString(id), "fl:-:P:" + compactUUIDString(id)} {
		kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button("Unfollow", data)}}}
		if dropped := scope.applyToKeyboard(kb); dropped != 0 {
			t.Fatalf("scope lost for %q", data)
		}
		actual, body := splitCallbackScope(*kb.InlineKeyboard[0][0].CallbackData)
		if actual.chatID == nil || actual.chatID.Value != -1001234567890 || body != data {
			t.Fatal("wrong scoped action")
		}
	}
}

func TestDeadLetterAlertIncludesQueueAction(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	n := common.AdminAlertNotification{ChatID: 7, Kind: common.AdminAlertDeadLetters, Count: 3}
	raw, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	publisher := NewAdminAlertPublisher(h.Client, chats, h.Texts, nil)
	if err := publisher.Publish(context.Background(), common.OutboxMessage{Payload: string(raw)}); err != nil {
		t.Fatal(err)
	}
	callbacks, _ := findKeyboardButtons(*calls)
	if len(callbacks) != 1 || callbacks[0] != "hub:outbox" {
		t.Fatalf("alert has no queue action: %+v", callbacks)
	}
}

func TestMembershipAlertPublisherLocalizesAndEscapesChatTitle(t *testing.T) {
	for _, joined := range []bool{true, false} {
		server, calls := newRecordingServer(t)
		h, chats := newTestHandler(t, server)
		n := common.AdminAlertNotification{ChatID: 42, Kind: common.AdminAlertChatMembership, MembershipChatID: -100, ChatTitle: "A <group> & friends", Joined: joined, Locale: common.LocaleEN}
		raw, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		publisher := NewAdminAlertPublisher(h.Client, chats, h.Texts, nil)
		if err := publisher.Publish(context.Background(), common.OutboxMessage{Payload: string(raw)}); err != nil {
			t.Fatal(err)
		}
		text := (*calls)[0]["text"].(string)
		want := "Bot removed from a chat"
		if joined {
			want = "Bot added to a chat"
		}
		if !strings.Contains(text, want) || !strings.Contains(text, "A &lt;group&gt; &amp; friends") || !strings.Contains(text, "-100") {
			t.Fatalf("wrong alert: %s", text)
		}
		server.Close()
	}
}

func TestHostPressureRendersMeasuredCPUSteal(t *testing.T) {
	for _, steal := range []float64{0, 1, 89} {
		t.Run(fmt.Sprint(steal), func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, chats := newTestHandler(t, server)
			n := common.AdminAlertNotification{ChatID: 7, Kind: common.AdminAlertHostPressure, Provider: "load", Detail: "6.50 / 4.00", CPUStealPercent: steal}
			raw, err := json.Marshal(n)
			if err != nil {
				t.Fatal(err)
			}
			publisher := NewAdminAlertPublisher(h.Client, chats, h.Texts, nil)
			if err := publisher.Publish(context.Background(), common.OutboxMessage{Payload: string(raw)}); err != nil {
				t.Fatal(err)
			}
			text := (*calls)[0]["text"].(string)
			if strings.Contains(text, "CPU steal") != (steal >= 10) {
				t.Fatalf("text=%s", text)
			}
			if steal >= 10 && !strings.Contains(text, "89.0%") {
				t.Fatalf("missing measured percentage: %s", text)
			}
		})
	}
}

func TestLegacyAlertHidesProviderAndWebhookPayloads(t *testing.T) {
	for _, kind := range []common.AdminAlertKind{common.AdminAlertWebhookBroken, common.AdminAlertProviderDown} {
		server, calls := newRecordingServer(t)
		h, chats := newTestHandler(t, server)
		n := common.AdminAlertNotification{ChatID: 7, Kind: kind, Provider: "test", Detail: "HTTP 502 private response"}
		raw, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		publisher := NewAdminAlertPublisher(h.Client, chats, h.Texts, nil)
		err = publisher.Publish(t.Context(), common.OutboxMessage{Payload: string(raw)})
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		body := findSendMessageText(t, *calls)
		if strings.Contains(body, "private response") || !strings.Contains(body, "http_502") {
			t.Fatal("unfiltered legacy alert")
		}
	}
}
