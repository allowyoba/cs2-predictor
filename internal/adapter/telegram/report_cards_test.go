package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func TestReportImagesKeepButtonsAndHiddenRowsPrivate(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		methods = append(methods, method)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			t.Error("expected media")
		} else {
			if method == "sendPhoto" {
				if len(r.MultipartForm.File["photo"]) != 1 || !strings.Contains(r.FormValue("caption"), "Player") {
					t.Error("lost milestone caption")
				}
			} else {
				if len(r.MultipartForm.File["card_media"]) != 1 || !strings.Contains(r.FormValue("rich_message"), "Player") {
					t.Error("lost table")
				}
				if len(methods) <= 2 && r.FormValue("reply_markup") == "" {
					t.Error("lost digest keyboard")
				}
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":88}}`))
	}))
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	cards := &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
	monthly := NewMonthlyDigestPublisher(h.Client, chats, h.Texts)
	annual := NewAnnualDigestPublisher(h.Client, chats, h.Texts)
	tournament := NewEventFinishedPublisher(h.Client, chats, h.Texts)
	milestones := NewMilestonePublisher(h.Client, chats, h.Texts)
	monthly.Cards, annual.Cards, tournament.Cards, milestones.Cards = cards, cards, cards, cards
	ctx := t.Context()
	rows := []common.DigestStanding{{DisplayName: "Player", Rank: 1, Points: 25}}
	board := common.EventFinishedNotification{ChatID: -1, EventName: "Cup", Standings: []common.StandingNotification{{DisplayName: "Player", Rank: 1, Points: 25}}}
	for _, tc := range []struct {
		p            common.OutboxPublisher
		notification any
	}{
		{monthly, common.MonthlyDigestNotification{ChatID: -1, Year: 2026, Month: 4, MonthStandings: rows}},
		{annual, common.AnnualDigestNotification{ChatID: -1, Year: 2026, YearStandings: rows}},
		{tournament, board},
		{milestones, common.MilestoneNotification{ChatID: -1, DisplayName: "Player", Milestone: 100}},
	} {
		body, err := json.Marshal(tc.notification)
		if err != nil {
			t.Fatal(err)
		}
		if err := tc.p.Publish(ctx, common.OutboxMessage{ID: uuid.New(), Payload: string(body)}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(methods, ",") != "sendRichMessage,sendRichMessage,sendRichMessage,sendPhoto" {
		t.Fatal("missing or duplicate media")
	}
	private := tournament.standingsCard(ctx, board, common.LocaleEN, resultBoardLayout{visibility: chat.ResultListsHidden}, false)
	if private.Value(cardIntentKey{}) != nil {
		t.Fatal("hidden leaderboard leaked into media")
	}
}

func TestMenuImageEditsOnceAndRespectsSourcePreference(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !strings.HasSuffix(r.URL.Path, "editMessageText") {
			t.Error("posted a second menu")
		}
		if calls == 1 {
			if r.ParseMultipartForm(8<<20) != nil || r.FormValue("message_id") != "27" || !strings.Contains(r.FormValue("rich_message"), "attach://card_media") {
				t.Error("missing menu image")
			}
		} else if strings.Contains(r.Header.Get("Content-Type"), "multipart") {
			t.Error("ignored media opt-out")
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":27}}`))
	}))
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	h.Cards = &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
	rows := []scoring.UserStanding{{DisplayName: "Player", Rank: 1, Points: 70}}
	id := common.ChatID{Value: -1}
	ctx := h.leaderboardCard(t.Context(), id, common.LocaleEN, "Cup", rows)
	msg := int64(27)
	for i := range 2 {
		if i == 1 {
			if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatVisualCards), false); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.respond(ctx, replyTarget{chatID: common.ChatID{Value: 42}, messageID: &msg}, "Player", nil); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal("unexpected edit count")
	}
}

func TestOptedInPrivateWidgetPrecedesDefaultCard(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	h, _, chats := widgetFixture(t, srv)
	id := common.ChatID{Value: -1}
	if err := chats.SetNotifyEnabled(t.Context(), common.ScopeChat, -1, string(common.ChatWidgets), true); err != nil {
		t.Fatal(err)
	}
	ctx := withWidget(context.Background(), h.Widgets, id, widgetView())
	ctx = withCard(ctx, &CardManager{Client: h.Client, Switches: chats}, id, matchcard.Scene{Kind: "ranking"})
	if _, err := h.Client.Call(ctx, "sendMessage", map[string]any{"chat_id": int64(42), "text": "Board"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0]["__method"] != "sendWidget" {
		t.Fatal("default photo overrode widget preference")
	}
	req := (*calls)[0]
	if req["width"] != nil || req["height"] != nil || req["protect_content"] != true || req["is_shared"] != false {
		t.Fatal("widget should use native sizing and private delivery")
	}
}

func TestGroupWidgetPreferenceKeepsConfiguredMediaAndSkipsSessions(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		methods = append(methods, method)
		if method == "sendPhoto" || method == "sendAnimation" {
			if r.ParseMultipartForm(8<<20) != nil || r.FormValue("message_thread_id") != "27" ||
				r.FormValue("caption") != "Board" || r.FormValue("reply_markup") == "" {
				t.Error("lost topic, text or keyboard")
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":88}}`))
	}))
	defer srv.Close()
	h, store, chats := widgetFixture(t, srv)
	id := common.ChatID{Value: -1}
	toggle := func(kind common.ChatNotificationKind, enabled bool) {
		t.Helper()
		if err := chats.SetNotifyEnabled(t.Context(), common.ScopeChat, id.Value, string(kind), enabled); err != nil {
			t.Fatal(err)
		}
	}
	toggle(common.ChatWidgets, true)
	ctx := withWidget(t.Context(), h.Widgets, id, widgetView())
	ctx = withCard(ctx, &CardManager{Client: h.Client, Switches: chats, Log: h.Log}, id, matchcard.Scene{Kind: "ranking", Entries: []matchcard.Entry{{Name: "A", Rank: 1}}})
	send := func() {
		t.Helper()
		payload := map[string]any{"chat_id": id.Value, "message_thread_id": int64(27), "reply_markup": &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button("Back", "back")}}}, "text": "Board"}
		if _, err := h.Client.Call(ctx, "sendMessage", payload); err != nil {
			t.Fatal(err)
		}
	}
	send()
	toggle(common.ChatWidgetMotion, true)
	send()
	toggle(common.ChatVisualCards, false)
	send()
	if strings.Join(methods, ",") != "sendPhoto,sendAnimation,sendMessage" || len(store.sessions) != 0 {
		t.Fatal("group widget displaced media, created a session or duplicated a post")
	}
}
