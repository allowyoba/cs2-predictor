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
	"unicode/utf8"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func scheduleFixture(t *testing.T) (*common.PollMessage, common.OutboxMessage) {
	t.Helper()
	start := time.Date(2026, 1, 1, 21, 30, 0, 0, time.UTC)
	topic := int64(12)
	s := &common.PollMessage{
		PollID: common.NewPollID(), ChatID: common.ChatID{Value: -2}, ReplyID: 23, TopicID: &topic,
		TelegramPollID: "match-poll", Locale: common.LocaleRU, Timezone: "Europe/Moscow",
		MatchStatus: string(competition.MatchNotStarted), ScheduledAt: &start,
	}
	body, _ := json.Marshal(common.PollMessageNotification{ChatID: s.ChatID.Value, PollID: s.PollID.Value.String()})
	return s, common.OutboxMessage{Type: common.PollScheduleEvent, Payload: string(body)}
}

func TestPollScheduleEditsOnlyOriginalKeyboardEvenDuringQuietHours(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	state, event := scheduleFixture(t)
	f, till := 0, 7*60
	chats.settings[-2] = chat.Settings{ChatID: state.ChatID, Timezone: state.Timezone, QuietFromMinute: &f, QuietToMinute: &till, Active: true}
	clock := common.FixedClock(state.ScheduledAt.Add(-time.Minute))
	store := &pollMessageStoreFake{state: state}
	p := WithQuietHours(&PollMessagePublisher{Store: store, Clock: clock, Client: h.Client, Texts: h.Texts}, chats, clock)
	if !p.Supports(event.Type) {
		t.Fatal("no publisher")
	}
	if err := p.Publish(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if err := p.Publish(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || store.marks != 1 || *state.MessageID != state.ReplyID {
		t.Fatal("duplicate or unacknowledged edit")
	}
	call := (*calls)[0]
	if call["__method"] != "editMessageReplyMarkup" || call["chat_id"] != float64(-2) ||
		call["message_id"] != float64(23) || len(call) != 4 {
		t.Error("expected a keyboard-only edit to the poll")
	}
	var kb InlineKeyboard
	data, _ := json.Marshal(call["reply_markup"])
	if json.Unmarshal(data, &kb) != nil || len(kb.InlineKeyboard) != 1 || len(kb.InlineKeyboard[0]) != 1 {
		t.Fatal("expected one button")
	}
	b := kb.InlineKeyboard[0][0]
	if b.Text != "Перенос · 02.01 00:30 МСК" || b.CallbackData == nil || *b.CallbackData != pollSchedulePrefix+state.PollID.Value.String() || len(*b.CallbackData) > callbackDataLimit {
		t.Error("wrong time, timezone or callback")
	}
	state.MessageID = nil
	state.VotingClosed = true
	if err := p.Publish(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[1]["__method"] != "editMessageReplyMarkup" {
		t.Fatal("did not clean up keyboard")
	}
	data, _ = json.Marshal((*calls)[1]["reply_markup"])
	if string(data) != `{"inline_keyboard":[]}` {
		t.Error("closed poll retained a keyboard")
	}
	state.MessageID = nil
	state.ChatID.Value = -3
	var discarded *common.DiscardedError
	if !errors.As(p.Publish(t.Context(), event), &discarded) || len(*calls) != 2 {
		t.Error("edit followed a changed destination")
	}
}

func TestPollScheduleOnlyRetriesSafeEdits(t *testing.T) {
	for _, test := range []struct {
		status int
		text   string
		result string
	}{
		{400, "message is not modified", "ok"},
		{400, "message to edit not found", "discard"},
		{403, "bot is not a member", "discard"},
		{429, "too many requests", "defer"},
		{502, "bad gateway", "retry"},
	} {
		t.Run(test.text, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/editMessageReplyMarkup") {
					t.Error("unexpected fallback")
				}
				w.WriteHeader(test.status)
				_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"%s","parameters":{"retry_after":3}}`, test.status, test.text)
			}))
			defer server.Close()
			h, _ := newTestHandler(t, server)
			s, event := scheduleFixture(t)
			store := &pollMessageStoreFake{state: s}
			p := &PollMessagePublisher{Store: store, Client: h.Client, Texts: h.Texts, Clock: h.Clock}
			err := p.Publish(common.WithQueuedDelivery(t.Context()), event)
			var discarded *common.DiscardedError
			var deferred *common.DeferredError
			got := "retry"
			switch {
			case err == nil:
				got = "ok"
			case errors.As(err, &discarded):
				got = "discard"
			case errors.As(err, &deferred) && deferred.HoldRecipient:
				got = "defer"
			}
			if got != test.result || (store.marks == 1) != (got == "ok") {
				t.Errorf("got %s, marks %d", got, store.marks)
			}
		})
	}
}

type pollMenuTrap struct{ *menuTestStore }

func (*pollMenuTrap) TouchMenu(context.Context, common.ChatID, int64, time.Time) error {
	panic("poll touched as menu")
}

func TestPollScheduleTapReadsFreshDataOnlyForOriginalGroupMember(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	state, _ := scheduleFixture(t)
	h.BotID = 51
	h.PollMessages = &pollMessageStoreFake{state: state}
	chats.settings[-2] = chat.Settings{ChatID: state.ChatID, Active: true, Locale: common.LocaleRU}
	chats.settings[-4] = chat.Settings{ChatID: common.ChatID{Value: -4}, Active: true, Locale: common.LocaleRU}
	data := pollSchedulePrefix + state.PollID.Value.String()
	topic, otherTopic := int64(12), int64(44)
	original := func() *Message {
		return &Message{Chat: Chat{ID: -2, Type: "supergroup"}, MessageThreadID: &topic, MessageID: 23, From: &User{ID: h.BotID}, Poll: &ElectionPoll{ID: "match-poll"}}
	}
	tap := func(m *Message) string {
		t.Helper()
		*calls = nil
		if err := h.handleCallback(t.Context(), &CallbackQuery{ID: "click", From: User{ID: 33}, Message: m, Data: &data}); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 1 || (*calls)[0]["__method"] != "answerCallbackQuery" || (*calls)[0]["callback_query_id"] != "click" {
			t.Fatal("button must reply once and privately")
		}
		text := recordedText((*calls)[0])
		if text == "" || utf8.RuneCountInString(text) > 200 {
			t.Fatal("bad callback length")
		}
		return text
	}
	h.MenuMessages = &pollMenuTrap{}
	if text := tap(original()); !strings.Contains(text, "02.01 00:30 МСК") || (*calls)[0]["show_alert"] != true {
		t.Error("wrong original time")
	}
	newTime := state.ScheduledAt.Add(time.Hour)
	state.ScheduledAt = &newTime
	if !strings.Contains(tap(original()), "01:30 МСК") {
		t.Error("tap used cached time")
	}
	state.MatchStatus = string(competition.MatchPostponed)
	if !strings.Contains(tap(original()), "Предварительное") {
		t.Error("missing provisional flag")
	}
	state.ScheduledAt = nil
	if text := tap(original()); !strings.Contains(text, "уточняется") || strings.Contains(text, "01:30") {
		t.Error("unknown date leaked old deadline")
	}
	state.Locale = common.LocaleEN
	state.ScheduledAt = &newTime
	state.Timezone = "America/New_York"
	if text := tap(original()); !strings.Contains(text, "Tentative start") || !strings.Contains(text, "01 Jan 17:30 EST") {
		t.Error("English timezone or status missing")
	}
	state.Locale = common.LocaleRU
	state.VotingClosed = true
	if tap(original()) != ru(t, "poll.schedule_closed") {
		t.Error("closed poll remained active")
	}
	state.VotingClosed = false
	closed := original()
	closed.Poll.IsClosed = true
	if tap(closed) != ru(t, "poll.schedule_closed") {
		t.Error("missed Telegram closure")
	}
	h.MenuMessages = nil
	for name, modify := range map[string]func(*Message){
		"wrong sender":   func(m *Message) { m.From.ID++ },
		"missing sender": func(m *Message) { m.From = nil },
		"wrong poll":     func(m *Message) { m.Poll.ID = "other" },
		"missing poll":   func(m *Message) { m.Poll = nil },
		"wrong message":  func(m *Message) { m.MessageID++ },
		"wrong chat":     func(m *Message) { m.Chat.ID = -4 },
		"wrong topic":    func(m *Message) { m.MessageThreadID = &otherTopic },
		"no topic":       func(m *Message) { m.MessageThreadID = nil },
		"forward":        func(m *Message) { m.ForwardOrigin = &struct{}{} },
	} {
		m := original()
		modify(m)
		if tap(m) != ru(t, "callback.expired") {
			t.Errorf("accepted %s", name)
		}
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleLeft})
	if tap(original()) != ru(t, "error.forbidden") {
		t.Error("former member could read the poll")
	}
}
