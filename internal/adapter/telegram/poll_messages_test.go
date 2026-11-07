package telegram

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

type pollMessageStoreFake struct {
	state *common.PollMessage
	marks int
}

func (f *pollMessageStoreFake) PollMessage(context.Context, common.PollID, string, time.Time) (*common.PollMessage, error) {
	return f.state, nil
}
func (f *pollMessageStoreFake) MarkPollMessageDelivered(_ context.Context, _ common.PollMessage, _ string, id int64) error {
	f.marks++
	f.state.MessageID = &id
	return nil
}
func TestPollMessagesReplyAndRememberDelivery(t *testing.T) {
	for _, eventType := range []string{"telegram.ai-forecast", "telegram.poll-gif", "telegram.poll-stream"} {
		t.Run(eventType, func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			texts, err := LoadTexts()
			if err != nil {
				t.Fatal(err)
			}
			id := common.NewPollID()
			topic := int64(9)
			confidence := 64
			state := &common.PollMessage{PollID: id, ChatID: common.ChatID{Value: -1}, ReplyID: 37, TopicID: &topic, Locale: common.LocaleRU, Timezone: "UTC", MatchID: common.NewMatchID(), First: "A & B", Second: "C", StreamURL: "https://twitch.tv/test", StreamLanguage: "en", StreamLocale: common.LocaleRU, Forecast: &common.AIForecast{Model: "free-model", Score: "2:1", Reason: "<unsafe> form", Confidence: &confidence, Facts: []string{"a < b"}, Missing: []string{"veto"}}}
			store := &pollMessageStoreFake{state: state}
			publisher := &PollMessagePublisher{Client: NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client()), Texts: texts, Store: store, Clock: common.SystemUTCClock(), MediaBaseURL: "https://example.org/app/"}
			payload, _ := json.Marshal(common.PollMessageNotification{PollID: id.Value.String(), ChatID: -1})
			message := common.OutboxMessage{Type: eventType, Payload: string(payload)}
			if err := publisher.Publish(context.Background(), message); err != nil {
				t.Fatal(err)
			}
			if err := publisher.Publish(context.Background(), message); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 || store.marks != 1 {
				t.Fatalf("duplicate send: %v marks=%d", *calls, store.marks)
			}
			call := (*calls)[0]
			if call["message_thread_id"] != float64(9) {
				t.Fatalf("topic context lost: %v", call)
			}
			if eventType == "telegram.ai-forecast" {
				reply := call["reply_parameters"].(map[string]any)
				if reply["message_id"] != float64(37) || reply["allow_sending_without_reply"] != false {
					t.Fatalf("AI reply context lost: %v", call)
				}
			} else if call["reply_parameters"] != nil {
				t.Fatalf("only AI may reply to poll: %v", call)
			}
			switch eventType {
			case "telegram.poll-gif":
				if call["__method"] != "sendAnimation" || !strings.Contains(call["animation"].(string), "motion=1") {
					t.Fatalf("GIF must be a standard animation: %v", call)
				}
			case "telegram.ai-forecast":
				text := call["text"].(string)
				if !strings.Contains(text, "64%") || strings.Contains(text, "<unsafe>") || !strings.Contains(text, "&lt;unsafe&gt;") {
					t.Fatalf("unsafe or incomplete analysis: %s", text)
				}
			}
		})
	}
}
func TestPollAnimationUsesGIFCompanionByDefault(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	_, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: id, Locale: common.LocaleRU, Active: true})
	for _, kind := range []common.ChatNotificationKind{common.ChatPollMedia, common.ChatWidgetMotion} {
		if err := chats.SetNotifyEnabled(context.Background(), common.ScopeChat, id.Value, string(kind), true); err != nil {
			t.Fatal(err)
		}
	}
	g := &PollGateway{chats: chats, MediaBaseURL: "https://example.org/app/"}
	p := prediction.Poll{ChatID: id, MatchID: common.NewMatchID()}
	payload := map[string]any{}
	if err := g.pollOptions(context.Background(), p, payload); err != nil {
		t.Fatal(err)
	}
	if payload["media"] != nil {
		t.Fatal("default GIF was put inside the native poll")
	}
	if err := chats.SetNotifyEnabled(context.Background(), common.ScopeChat, id.Value, string(common.ChatPollMP4), true); err != nil {
		t.Fatal(err)
	}
	if err := g.pollOptions(context.Background(), p, payload); err != nil {
		t.Fatal(err)
	}
	if payload["media"].(map[string]any)["type"] != "animation" {
		t.Fatal("MP4 opt-in missing")
	}
}
func TestPollCalendarLinkHasNoPlainDatePrefix(t *testing.T) {
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, competition.Team{ID: common.NewTeamID(), Name: "A"}, competition.Team{ID: common.NewTeamID(), Name: "B"})
	for _, line := range strings.Split(sent.description, "\n") {
		if strings.HasPrefix(line, "🕒 ") && !strings.HasPrefix(line, "🕒 <tg-time ") {
			t.Fatalf("duplicated date before calendar link: %s", line)
		}
	}
}
