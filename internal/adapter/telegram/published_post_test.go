package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
)

type postStoreStub struct {
	deliveryReceiptFake
	receipts map[string]bool
	post     common.PublishedPost
}

func (s *postStoreStub) Delivery(_ context.Context, key string) (json.RawMessage, error) {
	if s.receipts[key] {
		return json.RawMessage(`{}`), nil
	}
	return nil, nil
}
func (s *postStoreStub) FindPost(_ context.Context, post common.PublishedPost) (common.PublishedPost, error) {
	if s.post.Key == post.Key && post.ChatID == s.post.ChatID && post.TopicID == s.post.TopicID {
		return s.post, nil
	}
	return post, nil
}
func (s *postStoreStub) SavePostDelivery(_ context.Context, key string, post common.PublishedPost) error {
	s.post = post
	s.receipts[key] = true
	return nil
}

func TestCorrectedResultEditsOnceAndPreservesTopic(t *testing.T) {
	for _, plain := range []bool{false, true} {
		t.Run(fmt.Sprint(plain), func(t *testing.T) {
			srv, calls := newRecordingServer(t)
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			ctx := context.Background()
			id := common.ChatID{Value: -1}
			if _, err := chats.Save(ctx, chat.Settings{ChatID: id, ResultPlainText: plain, Locale: common.LocaleEN, Active: true}); err != nil {
				t.Fatal(err)
			}
			store := &postStoreStub{receipts: map[string]bool{}}
			pub := NewMatchResultPublisher(h.Client, chats, h.Texts, "")
			pub.Receipts = store
			topic := int64(5)
			poll := uuid.NewString()
			for i, score := range []string{"2:1", "1:2"} {
				n := common.MatchResultNotification{EventID: uuid.NewString(), ChatID: id.Value, TopicID: &topic, FirstTeam: "A", SecondTeam: "B", Score: score, Corrected: i > 0, Standings: []common.StandingNotification{{Rank: 1, DisplayName: "Player", Points: i + 2}}}
				body, err := json.Marshal(n)
				if err != nil {
					t.Fatal(err)
				}
				event := common.OutboxMessage{ID: uuid.New(), AggregateID: poll, Payload: string(body)}
				for range 2 {
					if err := pub.Publish(ctx, event); err != nil {
						t.Fatal(err)
					}
				}
			}
			if len(*calls) != 2 || store.post.MessageID != 1 || store.post.TopicID != topic {
				t.Fatal("duplicate send or missing binding")
			}
			first, last := (*calls)[0], (*calls)[1]
			if first["message_thread_id"] != float64(topic) || last["message_thread_id"] != nil || last["__method"] != "editMessageText" || last["message_id"] != float64(1) {
				t.Fatal("correction did not edit the first result")
			}
			raw, _ := json.Marshal(last)
			if !strings.Contains(string(raw), "Result corrected") || !strings.Contains(string(raw), "1:2") || !strings.Contains(string(raw), "Player") {
				t.Fatal("missing correction label, score or standings")
			}
		})
	}
}

func TestPostReplacesOnlyExplicitlyUneditableMessages(t *testing.T) {
	for _, tc := range []struct {
		description string
		calls       int
		failure     bool
	}{
		{"message to edit not found", 2, false}, {"message is not modified", 1, false}, {"unknown", 1, true}, {"", 1, true},
	} {
		t.Run(tc.description, func(t *testing.T) {
			var methods []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.URL.Path)
				if strings.HasSuffix(r.URL.Path, "editMessageText") {
					if tc.description == "" {
						_, _ = w.Write([]byte("invalid"))
						return
					}
					_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":400,"description":%q}`, tc.description)
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":19}}`))
			}))
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			post := common.PublishedPost{ChatID: -1, MessageID: 5}
			err := publishPost(context.Background(), h.Client, chats, map[string]any{"chat_id": int64(-1), "text": "Correction"}, &post)
			if (err != nil) != tc.failure || len(methods) != tc.calls || (tc.calls == 2 && post.MessageID != 19) {
				t.Fatal("unsafe or missing edit fallback")
			}
		})
	}
}

func TestEditPostChangesCardWithoutSendingNewMedia(t *testing.T) {
	for _, kind := range []string{"photo", "animation", "rich_photo", "rich_animation"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				method, field := "editMessageMedia", "media"
				if strings.HasPrefix(kind, "rich_") {
					method, field = "editMessageText", "rich_message"
				}
				if !strings.HasSuffix(r.URL.Path, method) || r.ParseMultipartForm(10<<20) != nil || r.FormValue("message_id") != "6" || !strings.Contains(r.FormValue(field), "attach://card_media") || !strings.Contains(r.FormValue(field), "2:1") {
					t.Error("wrong edit method or incomplete update")
				}
				if len(r.MultipartForm.File["card_media"]) != 1 {
					t.Error("missing attachment")
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":6}}`))
			}))
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			post := common.PublishedPost{ChatID: -1, MessageID: 6, Media: kind}
			ctx := withCard(context.Background(), &CardManager{Client: h.Client, Switches: chats}, common.ChatID{Value: -1}, matchcard.Scene{Kind: "result", First: "A", Second: "B", Score: "2:1"})
			ctx = richContext(ctx, []any{richParagraph("2:1")})
			err := publishPost(ctx, h.Client, chats, map[string]any{"chat_id": int64(-1), "text": "2:1"}, &post)
			if err != nil || calls != 1 {
				t.Fatal("card not edited exactly once")
			}
		})
	}
}

func TestLongCorrectionKeepsForecastInsideMediaCaption(t *testing.T) {
	for _, kind := range []string{"photo", "animation"} {
		t.Run(kind, func(t *testing.T) {
			srv, calls := newRecordingServer(t)
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			post := common.PublishedPost{ChatID: -1, MessageID: 6, Media: kind}
			text := "<b>Corrected 2:1</b>\n\n<tg-spoiler>Hidden &amp; private</tg-spoiler>\n\n" + strings.Repeat("Long name\n", 150)
			body := map[string]any{"chat_id": int64(-1), "parse_mode": "HTML", "text": text}
			if err := publishPost(t.Context(), h.Client, chats, body, &post); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 || (*calls)[0]["__method"] != "editMessageCaption" || (*calls)[0]["parse_mode"] != "HTML" ||
				(*calls)[0]["caption"] != boundedHTMLCaption(text) || body["text"] != text {
				t.Fatal("incorrect correction caption or replacement")
			}
		})
	}
}

func TestPostRejectsAnotherTopicBeforeTelegram(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	post := common.PublishedPost{ChatID: -1, MessageID: 6, TopicID: 5}
	err := publishPost(context.Background(), h.Client, chats, map[string]any{"chat_id": int64(-1), "message_thread_id": int64(4)}, &post)
	if err == nil || len(*calls) != 0 {
		t.Fatal("cross-topic edit")
	}
}

func TestPostRefreshesWidgetDataBeforeCaption(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	h, store, chats := widgetFixture(t, srv)
	ctx := context.Background()
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatWidgets), true); err != nil {
		t.Fatal(err)
	}
	ctx = withWidget(ctx, h.Widgets, common.ChatID{Value: -1}, widgetView())
	post := common.PublishedPost{ChatID: 42, MessageID: 6, Media: "widget"}
	if err := publishPost(ctx, h.Client, chats, map[string]any{"chat_id": int64(42), "text": "2:1"}, &post); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[0]["__method"] != "editMessageWidgetData" || (*calls)[1]["__method"] != "editMessageCaption" || len(store.sessions) != 1 {
		t.Fatal("incorrect widget refresh")
	}
}
