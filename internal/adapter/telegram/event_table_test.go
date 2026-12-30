package telegram

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestEventTableModesKeepTopicAndUsePrivateRankingAction(t *testing.T) {
	for _, test := range []struct {
		mode   chat.EventTableMode
		last   int
		button bool
		method string
	}{{chat.EventTableDefault, 7, false, "sendRichMessage"}, {chat.EventTableFull, 7, false, "sendRichMessage"}, {chat.EventTableTopFive, 5, true, "sendRichMessage"}, {chat.EventTableCompact, 3, true, "sendMessage"}} {
		t.Run(fmt.Sprint(test.mode), func(t *testing.T) {
			srv, calls := newRecordingServer(t)
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			ctx := t.Context()
			id := common.ChatID{Value: -1}
			if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, EventTableMode: test.mode, ResultLeaderboardSize: 10}); err != nil {
				t.Fatal(err)
			}
			event := uuid.NewString()
			topic := int64(32)
			n := common.EventFinishedNotification{ChatID: id.Value, TopicID: &topic, EventName: "Invite", EventID: event}
			for i := 1; i <= 7; i++ {
				n.Standings = append(n.Standings, common.StandingNotification{DisplayName: fmt.Sprintf("User%d", i), Rank: i, Points: 11 - i})
			}
			raw, err := json.Marshal(n)
			if err != nil {
				t.Fatal(err)
			}
			pub := NewEventFinishedPublisher(h.Client, chats, h.Texts)
			if err := pub.Publish(ctx, common.OutboxMessage{Payload: string(raw)}); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 {
				t.Fatal("expected one report")
			}
			call := (*calls)[0]
			if call["__method"] != test.method || call["message_thread_id"] != float64(topic) {
				t.Fatal("report format or topic lost")
			}
			body, _ := json.Marshal(call)
			if !strings.Contains(string(body), fmt.Sprintf("User%d", test.last)) || strings.Contains(string(body), fmt.Sprintf("User%d", test.last+1)) {
				t.Fatal("wrong number of visible standings")
			}
			if strings.Contains(string(body), "stats:notif:event:"+event) != test.button {
				t.Fatal("missing or unexpected full ranking button")
			}
		})
	}
}

func TestEventTableProtectsHiddenMajorListsAndLegacyMessages(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	p := NewEventFinishedPublisher(h.Client, chats, h.Texts)
	settings := chat.Settings{EventTableMode: chat.EventTableCompact}
	n := common.EventFinishedNotification{Standings: []common.StandingNotification{{Rank: 1, DisplayName: "Private <1>"}}, FinalStandings: []common.StandingNotification{{Rank: 1, DisplayName: "Final"}}, MajorFinal: true}
	layout := resultBoardLayout{visibility: chat.ResultListsMajorFinalOpen, hasFinal: true}
	if eventTable(&settings, &n, &layout) != chat.EventTableFull {
		t.Fatal("truncated a legacy report without a working link")
	}
	n.EventID = uuid.NewString()
	if eventTable(&settings, &n, &layout) != chat.EventTableCompact {
		t.Fatal("wrong mode")
	}
	text := p.compactSummary(n, common.LocaleEN, layout, false)
	open, hidden, ok := strings.Cut(text, "<tg-spoiler>")
	if !ok || strings.Contains(open, "Private") || !strings.Contains(open, "Final") || !strings.Contains(hidden, "Private &lt;1&gt;") {
		t.Fatal("hidden rows exposed or not escaped")
	}
}

func TestEventTableRequiresManagerAndIgnoresRepeatedChoice(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	ctx := t.Context()
	id := common.ChatID{Value: -1}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, ResultLeaderboardSize: 15}); err != nil {
		t.Fatal(err)
	}
	for _, manager := range []bool{false, true} {
		if manager {
			h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
		}
		for _, data := range []string{"cfg:event_table:2", "cfg:notification_mode:1"} {
			cb := &CallbackQuery{ID: "test", From: User{ID: 1}, Message: &Message{Chat: Chat{ID: id.Value, Type: "group"}}, Data: &data}
			for range 2 {
				if err := h.handleCallback(ctx, managementTap(cb)); err != nil {
					t.Fatal(err)
				}
			}
		}
		got, err := chats.Find(ctx, id)
		if err != nil || got == nil || (got.EventTableMode == chat.EventTableTopFive) != manager || got.ResultLeaderboardSize != 15 || (got.NotificationMode == chat.NotifyDetailed) != manager {
			t.Fatal("unexpected permission or settings change")
		}
	}
}
