package telegram

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestPollPinLifecycle(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "default off", true: "enabled"}[on], func(t *testing.T) {
			ctx := context.Background()
			server, calls := newRecordingServer(t)
			defer server.Close()
			client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
			texts, err := LoadTexts()
			if err != nil {
				t.Fatal(err)
			}
			chats := newFakeChats()
			chatID := common.ChatID{Value: -1}
			if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
				t.Fatal(err)
			}
			if on {
				if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatPinPolls), true); err != nil {
					t.Fatal(err)
				}
			}
			eventID, matchID := common.NewEventID(), common.NewMatchID()
			catalog := &dataCatalog{events: map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: competition.GameCS2}}, unstartedMatches: map[common.EventID][]competition.Match{eventID: {{ID: matchID, EventID: eventID}}}}
			gateway := NewPollGateway(client, catalog, chats, texts, slog.Default(), PollEnrichmentSources{})
			poll := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: matchID, ClosesAt: time.Now().Add(time.Hour)}
			sent, err := gateway.Send(ctx, poll)
			if err != nil {
				t.Fatal(err)
			}
			poll.TelegramMessageID = &sent.MessageID
			pins := 0
			for _, c := range *calls {
				if c["__method"] == "pinChatMessage" {
					pins++
					if c["message_id"] != float64(sent.MessageID) || c["disable_notification"] != true {
						t.Fatalf("bad pin: %v", c)
					}
				}
			}
			if (pins == 1) != on {
				t.Fatalf("pin count %d, enabled %v", pins, on)
			}
			*calls = nil
			if err := gateway.Close(ctx, poll); err != nil {
				t.Fatal(err)
			}
			for _, c := range *calls {
				if c["__method"] == "unpinChatMessage" {
					t.Fatal("match start must keep pin")
				}
			}
			// Turning the option off must still allow the result to remove an existing pin.
			if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatPinPolls), false); err != nil {
				t.Fatal(err)
			}
			*calls = nil
			n := common.MatchResultNotification{ChatID: chatID.Value, EventID: eventID.Value.String(), ReplyToMessageID: &sent.MessageID}
			payload, err := json.Marshal(n)
			if err != nil {
				t.Fatal(err)
			}
			pub := NewMatchResultPublisher(client, chats, texts, "")
			if err := pub.Publish(ctx, common.OutboxMessage{Payload: string(payload)}); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 2 || (*calls)[0]["__method"] != "sendRichMessage" || (*calls)[1]["__method"] != "unpinChatMessage" || (*calls)[1]["message_id"] != float64(sent.MessageID) {
				t.Fatalf("result must send then unpin exact poll: %v", *calls)
			}
			*calls = nil
			if err := gateway.Cancel(ctx, poll); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 2 || (*calls)[1]["__method"] != "unpinChatMessage" {
				t.Fatalf("cancel must unpin: %v", *calls)
			}
		})
	}
}

func TestRegisterCommandsClearsLegacyDefault(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	if err := RegisterCommands(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	for i, lang := range []string{"", "ru", "en"} {
		c := (*calls)[i]
		if c["__method"] != "deleteMyCommands" || c["language_code"] != lang || c["scope"].(map[string]any)["type"] != "default" {
			t.Fatalf("legacy scope not cleared: %v", c)
		}
	}
}
