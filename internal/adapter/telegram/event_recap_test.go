package telegram

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func recapMessage(t *testing.T, event string, points int) common.OutboxMessage {
	t.Helper()
	topic := int64(32)
	n := common.EventFinishedNotification{ChatID: -1, TopicID: &topic, EventName: "Invite", EventID: event,
		Standings: []common.StandingNotification{{Rank: 1, DisplayName: "Example", Points: points}}}
	raw, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	return common.OutboxMessage{ID: uuid.New(), Type: "telegram.event-finished", AggregateType: "EVENT", AggregateID: event, Payload: string(raw)}
}

func TestEventRecapRetriesAndCorrectedBoard(t *testing.T) {
	for _, tc := range []struct {
		name, send string
		mode       chat.EventTableMode
		visibility chat.ResultListVisibility
		button     bool
	}{
		{"top five", "sendRichMessage", chat.EventTableTopFive, chat.ResultListsOpen, true},
		{"full", "sendRichMessage", chat.EventTableFull, chat.ResultListsOpen, false},
		{"compact", "sendMessage", chat.EventTableCompact, chat.ResultListsOpen, true},
		{"hidden", "sendMessage", chat.EventTableFull, chat.ResultListsHidden, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, calls := newRecordingServer(t)
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			ctx := t.Context()
			id := common.ChatID{Value: -1}
			if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, EventTableMode: tc.mode, ResultPlainText: true, ResultListVisibility: tc.visibility}); err != nil {
				t.Fatal(err)
			}
			if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatNotifyEventFinished), true); err != nil {
				t.Fatal(err)
			}
			event := uuid.NewString()
			pub := NewEventFinishedPublisher(h.Client, chats, h.Texts)
			store := &postStoreStub{receipts: map[string]bool{}}
			pub.Receipts = store
			for _, points := range []int{20, 23} {
				m := recapMessage(t, event, points)
				for range 2 {
					if err := pub.Publish(ctx, m); err != nil {
						t.Fatal(err)
					}
				}
			}
			if len(*calls) != 2 || len(store.receipts) != 2 || store.post.Key != "event:"+event || store.post.TopicID != 32 || store.post.MessageID != 1 {
				t.Fatal("duplicate delivery or missing tournament reference")
			}
			first, edit := (*calls)[0], (*calls)[1]
			if first["__method"] != tc.send || first["message_thread_id"] != float64(32) || edit["message_thread_id"] != nil || edit["__method"] != "editMessageText" || edit["message_id"] != float64(1) {
				t.Fatal("expected an initial send and one edit in the same topic")
			}
			raw, _ := json.Marshal(edit)
			if !strings.Contains(string(raw), "Standings updated") || !strings.Contains(string(raw), "23") || strings.Contains(string(raw), "stats:notif:event:"+event) != tc.button {
				t.Fatal("incomplete corrections or incorrect private ranking link")
			}
			if tc.visibility == chat.ResultListsHidden {
				before, after, ok := strings.Cut(stringValue(edit["text"]), "<tg-spoiler>")
				if !ok || strings.Contains(before, "Example") || !strings.Contains(after, "Example") || edit["rich_message"] != nil {
					t.Fatal("exposed a hidden ranking")
				}
			}
		})
	}
}

func TestEventRecapRechecksSubscriptionAfterQuietHours(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	chats, _ := quietChat(t, minutesAt(0), minutesAt(7))
	pub := NewEventFinishedPublisher(h.Client, chats, h.Texts)
	store := &postStoreStub{receipts: map[string]bool{}}
	pub.Receipts = store
	ctx := t.Context()
	setEnabled := func(on bool) {
		t.Helper()
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatNotifyEventFinished), on); err != nil {
			t.Fatal(err)
		}
	}
	setEnabled(true)
	m := recapMessage(t, uuid.NewString(), 15)
	var deferred *common.DeferredError
	if err := WithQuietHours(pub, chats, common.FixedClock(atMoscow(t, 2))).Publish(ctx, m); !errors.As(err, &deferred) {
		t.Fatal("automatic recap was not deferred")
	}
	setEnabled(false)
	var discarded *common.DiscardedError
	day := WithQuietHours(pub, chats, common.FixedClock(atMoscow(t, 7)))
	if err := day.Publish(ctx, m); !errors.As(err, &discarded) || common.OperationalFailure(err) != "expired" || len(*calls) != 0 || len(store.receipts) != 0 {
		t.Fatal("opt-out during quiet hours did not stop pending recap")
	}
	m.AggregateType = "EVENT_REPLAY"
	m.ID = uuid.New()
	for range 2 {
		if err := day.Publish(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if len(*calls) != 1 || store.post.Key != "" || !store.receipts[m.ID.String()] {
		t.Fatal("requested replay needs a separate receipt and no automatic binding")
	}
	setEnabled(true)
	m = recapMessage(t, "", 16)
	m.AggregateID = uuid.NewString()
	for range 2 {
		if err := day.Publish(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if len(*calls) != 2 || store.post.Key != "" || !store.receipts[m.ID.String()] {
		t.Fatal("legacy recap should get a receipt without a guessed reference")
	}
	m = recapMessage(t, uuid.NewString(), 17)
	m.AggregateID = uuid.NewString()
	if err := day.Publish(ctx, m); !errors.As(err, &discarded) || len(*calls) != 2 {
		t.Fatal("accepted a different tournament")
	}
}

func TestEventRecapRefreshesOnlyOneMediaMessage(t *testing.T) {
	for _, tc := range []struct {
		name, previous, method, field string
		motion, disabled              bool
	}{
		{"enabled after text", "", "editMessageText", "rich_message", false, false},
		{"photo by default", "photo", "editMessageMedia", "media", false, false},
		{"motion enabled", "photo", "editMessageMedia", "media", true, false},
		{"motion disabled", "animation", "editMessageMedia", "media", false, false},
		{"rich correction", "rich_animation", "editMessageText", "rich_message", false, false},
		{"opt out", "photo", "editMessageCaption", "caption", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			event := uuid.NewString()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if !strings.HasSuffix(r.URL.Path, "/"+tc.method) {
					t.Error("wrong edit method")
					return
				}
				var updated, markup string
				if tc.disabled {
					var body struct {
						Message int64           `json:"message_id"`
						Caption string          `json:"caption"`
						Markup  json.RawMessage `json:"reply_markup"`
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.Message != 12 {
						t.Error("lost message on caption edit")
						return
					}
					updated, markup = body.Caption, string(body.Markup)
				} else {
					if r.ParseMultipartForm(8<<20) != nil || r.FormValue("message_id") != "12" || r.FormValue("message_thread_id") != "" {
						t.Error("incorrect edit target")
						return
					}
					updated, markup = r.FormValue(tc.field), r.FormValue("reply_markup")
					f, _, err := r.FormFile("card_media")
					if err != nil {
						t.Error("no card")
						return
					}
					defer func() { _ = f.Close() }()
					data, err := io.ReadAll(f)
					magic, kind := "\x89PNG", "photo"
					if tc.motion {
						magic, kind = "GIF89a", "animation"
					}
					if err != nil || !bytes.HasPrefix(data, []byte(magic)) || !strings.Contains(updated, kind) || !strings.Contains(updated, "attach://card_media") {
						t.Error("wrong media or attachment")
					}
				}
				if !strings.Contains(updated, "Standings updated") || !strings.Contains(updated, "34") || !strings.Contains(markup, "stats:notif:event:"+event) {
					t.Error("lost corrected score or full standings")
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":12}}`)
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			ctx := t.Context()
			id := common.ChatID{Value: -1}
			if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, EventTableMode: chat.EventTableCompact}); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[common.ChatNotificationKind]bool{common.ChatNotifyEventFinished: true, common.ChatWidgetMotion: tc.motion} {
				if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(k), v); err != nil {
					t.Fatal(err)
				}
			}
			if tc.disabled {
				if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatVisualCards), false); err != nil {
					t.Fatal(err)
				}
			}
			pub := NewEventFinishedPublisher(h.Client, chats, h.Texts)
			pub.Cards = &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
			pub.Receipts = &postStoreStub{receipts: map[string]bool{}, post: common.PublishedPost{ChatID: -1, TopicID: 32, Key: "event:" + event, MessageID: 12, Media: tc.previous}}
			m := recapMessage(t, event, 34)
			for range 2 {
				if err := pub.Publish(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			if calls.Load() != 1 {
				t.Fatal("correction produced duplicate messages")
			}
		})
	}
}

func TestEventRecapHidesPreviouslyVisibleAttachment(t *testing.T) {
	ctx := t.Context()
	cover, err := matchcard.DefaultRenderer.Render(ctx, matchcard.Scene{Kind: "ranking", Header: "Tournament results", Footer: "Invite", Detail: "Standings in the caption"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/editMessageMedia") || r.ParseMultipartForm(8<<20) != nil || r.FormValue("message_id") != "12" {
			t.Error("wrong media target")
			return
		}
		f, _, err := r.FormFile("card_media")
		if err != nil {
			t.Error("missing cover")
			return
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(f)
		if err != nil || !bytes.Equal(b, cover.Data) {
			t.Error("cover contains hidden data")
		}
		var m struct {
			Caption string
			Type    string
		}
		if json.Unmarshal([]byte(r.FormValue("media")), &m) != nil || m.Type != "photo" {
			t.Error("expected a static cover")
		}
		before, after, ok := strings.Cut(m.Caption, "<tg-spoiler>")
		if !ok || strings.Contains(before, "Example") || !strings.Contains(after, "Example") {
			t.Error("standings escaped the spoiler")
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":12,"photo":[{}]}}`)
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -1}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, EventTableMode: chat.EventTableCompact, ResultListVisibility: chat.ResultListsHidden}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatNotifyEventFinished), true); err != nil {
		t.Fatal(err)
	}
	event := uuid.NewString()
	store := &postStoreStub{receipts: map[string]bool{}, post: common.PublishedPost{ChatID: -1, TopicID: 32, Key: "event:" + event, MessageID: 12, Media: "animation"}}
	pub := NewEventFinishedPublisher(h.Client, chats, h.Texts)
	pub.Cards = &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
	pub.Receipts = store
	if err := pub.Publish(ctx, recapMessage(t, event, 34)); err != nil || calls.Load() != 1 || store.post.Media != "photo" {
		t.Fatal("hidden standings were not protected")
	}
}

func TestEditPostFallbackOnlyOnExplicitMediaRejection(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		want        int32
	}{
		{"rejected", `{"ok":false,"error_code":400,"description":"ANIMATIONS_FORBIDDEN"}`, 2},
		{"unknown", "invalid", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if !strings.HasSuffix(r.URL.Path, "/editMessageMedia") || r.ParseMultipartForm(8<<20) != nil || r.FormValue("message_id") != "12" {
					t.Error("fallback sent a new message")
					return
				}
				if n == 1 {
					if !strings.Contains(r.FormValue("media"), "animation") {
						t.Error("expected GIF first")
					}
					_, _ = io.WriteString(w, tc.reply)
					return
				}
				if !strings.Contains(r.FormValue("media"), "photo") {
					t.Error("expected static fallback")
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":12,"photo":[{}]}}`)
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			ctx := t.Context()
			if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatWidgetMotion), true); err != nil {
				t.Fatal(err)
			}
			ctx = withCard(ctx, &CardManager{Client: h.Client, Switches: chats, Log: h.Log}, common.ChatID{Value: -1}, matchcard.Scene{Kind: "result", First: "A", Second: "B", Score: "1:2"})
			post := common.PublishedPost{ChatID: -1, MessageID: 12, Media: "animation"}
			err := publishPost(ctx, h.Client, chats, map[string]any{"chat_id": int64(-1), "text": "1:2"}, &post)
			if calls.Load() != tc.want || (err == nil) != (tc.want == 2) || (tc.want == 2) != (post.Media == "photo") {
				t.Fatal("unsafe or missing format fallback")
			}
		})
	}
}
