package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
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
	for _, eventType := range []string{"telegram.poll-stream"} {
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
			publisher := &PollMessagePublisher{Client: NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client()), Texts: texts, Store: store, Clock: common.SystemUTCClock()}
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
			if call["reply_parameters"] != nil {
				t.Fatalf("stream must not reply: %v", call)
			}
		})
	}
}
func TestPollAnimationEmbedsGIFByDefault(t *testing.T) {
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
	var failMedia atomic.Bool
	mediaServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMedia.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/gif")
		_, _ = w.Write([]byte("GIF89a-test-card"))
	}))
	defer mediaServer.Close()
	g := &PollGateway{chats: chats, client: NewClient(Config{}, mediaServer.Client()), MediaBaseURL: mediaServer.URL}
	p := prediction.Poll{ChatID: id, MatchID: common.NewMatchID()}
	payload := map[string]any{}
	if err := g.pollOptions(context.Background(), p, payload); err != nil {
		t.Fatal(err)
	}
	if media := payload["media"].(map[string]any); media["type"] != "animation" || media["media"] != "attach://poll_card" {
		t.Fatalf("GIF must be embedded: %v", payload)
	}
	if file, ok := payload["poll_card"].(inputFile); !ok || file.Name != "poll-card.gif" || !strings.HasPrefix(string(file.Data), "GIF89a") {
		t.Fatal("GIF attachment missing")
	}

	body, contentType, err := encodeCallPayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/sendPoll", body)
	request.Header.Set("Content-Type", contentType)
	if err := request.ParseMultipartForm(1 << 20); err != nil {
		t.Fatal(err)
	}
	if request.FormValue("media") != `{"media":"attach://poll_card","type":"animation"}` || request.MultipartForm.File["poll_card"][0].Filename != "poll-card.gif" {
		t.Fatal("sendPoll multipart attachment lost")
	}
	failMedia.Store(true)
	payload = map[string]any{}
	if err := g.pollOptions(context.Background(), p, payload); err != nil {
		t.Fatal(err)
	}
	if media := payload["media"].(map[string]any); media["type"] != "photo" || strings.Contains(media["media"].(string), "motion=1") {
		t.Fatalf("failed GIF must fall back to embedded still: %v", payload)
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

func TestLegacyPollGIFIsDiscarded(t *testing.T) {
	p := &PollMessagePublisher{}
	err := p.Publish(context.Background(), common.OutboxMessage{Type: "telegram.poll-gif", Payload: `{"pollId":"` + common.NewPollID().Value.String() + `"}`})
	var discarded *common.DiscardedError
	if !errors.As(err, &discarded) {
		t.Fatalf("legacy GIF must not be sent: %v", err)
	}
}

func TestLegacyAIRevealIsDiscarded(t *testing.T) {
	p := &PollMessagePublisher{}
	err := p.Publish(context.Background(), common.OutboxMessage{Type: "telegram.ai-forecast", Payload: `{"pollId":"` + common.NewPollID().Value.String() + `"}`})
	var discarded *common.DiscardedError
	if !errors.As(err, &discarded) {
		t.Fatalf("AI reply must be discarded: %v", err)
	}
}

type matchMediaChats struct {
	*fakeChats
	modes map[int64]string
}

func (s matchMediaChats) PollMediaMode(_ context.Context, id common.ChatID) (string, error) {
	return s.modes[id.Value], nil
}

func TestMatchCardUsesEachChatsPollMode(t *testing.T) {
	chats := matchMediaChats{newFakeChats(), map[int64]string{-2: "ANIMATION", -3: "NONE", -4: "PHOTO"}}
	g := PollGateway{chats: chats, Cards: &CardManager{Switches: chats}}
	event := &competition.Event{Name: "Open"}
	match := &competition.Match{
		ID:         common.NewMatchID(),
		FirstTeam:  &competition.Team{ID: common.NewTeamID(), Name: "Blue"},
		SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "星"},
	}
	for _, tc := range []struct {
		id          int64
		want, magic string
		prefs       map[string]bool
	}{
		{-1, "photo", "\x89PNG", nil},
		{-2, "animation", "GIF89a", map[string]bool{"poll_media": false}},
		{-3, "", "", map[string]bool{"poll_media": true}},
		{-4, "photo", "\x89PNG", map[string]bool{"widget_motion": true, "poll_media": true}},
		{-1, "photo", "\x89PNG", map[string]bool{"widget_motion": true}},
	} {
		id := common.ChatID{Value: tc.id}
		poll := prediction.Poll{ChatID: id, MatchID: match.ID}
		payload := map[string]any{}
		if err := g.pollOptionsForMatch(t.Context(), poll, payload, match, event, tc.prefs, &chat.Settings{ChatID: id}); err != nil {
			t.Fatal(err)
		}
		media, ok := payload["media"].(map[string]any)
		file, attached := payload["poll_card"].(inputFile)
		if tc.want == "" {
			if ok || attached {
				t.Fatal("disabled poll contains media")
			}
			continue
		}
		if !ok || media["type"] != tc.want || !attached || !strings.HasPrefix(string(file.Data), tc.magic) {
			t.Fatalf("expected a %s attachment", tc.want)
		}
	}
}
