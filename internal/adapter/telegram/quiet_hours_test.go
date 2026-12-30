package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// A chat's quiet hours hold proactive messages instead of dropping them,
// and hold nothing that would be worthless late.

// recordingPublisher stands in for whatever is being wrapped.
type recordingPublisher struct {
	published  int
	silentChat int64
}

func (p *recordingPublisher) Supports(string) bool { return true }
func (p *recordingPublisher) Publish(ctx context.Context, _ common.OutboxMessage) error {
	p.silentChat, _ = ctx.Value(silentChatKey{}).(int64)
	p.published++
	return nil
}

// quietChat stores one chat with the given window, and returns the
// repository plus a message addressed to it.
func quietChat(t *testing.T, from, to *int) (*fakeChats, common.OutboxMessage) {
	t.Helper()
	chats := newFakeChats()
	chatID := common.ChatID{Value: -1}
	if _, err := chats.Save(context.Background(), chat.Settings{
		ChatID: chatID, Locale: common.LocaleRU, Timezone: "Europe/Moscow", Active: true,
		QuietFromMinute: from, QuietToMinute: to,
	}); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"chatId": chatID.Value, "eventName": "Major"})
	if err != nil {
		t.Fatal(err)
	}
	return chats, common.OutboxMessage{Type: "telegram.big-event-discovered", Payload: string(payload)}
}

func minutesAt(h int) *int {
	v := h * 60
	return &v
}

// atMoscow is an instant that reads as this hour in the chat's zone.
func atMoscow(t *testing.T, hour int) time.Time {
	t.Helper()
	return time.Date(2026, time.March, 10, hour, 0, 0, 0, chat.ZoneOrDefault("Europe/Moscow"))
}

func TestQuietHours_HoldsAMessageUntilTheWindowEnds(t *testing.T) {
	chats, message := quietChat(t, minutesAt(23), minutesAt(8))
	inner := &recordingPublisher{}
	publisher := WithQuietHours(inner, chats, common.FixedClock(atMoscow(t, 3)))

	err := publisher.Publish(context.Background(), message)

	var deferred *common.DeferredError
	if !errors.As(err, &deferred) {
		t.Fatalf("expected the message to be held, got %v", err)
	}
	if deferred.Until.Hour() != 8 {
		t.Fatalf("held until %s, want the end of the window", deferred.Until)
	}
	if inner.published != 0 {
		t.Fatal("nothing may be posted while a chat is quiet")
	}
	// Held, not dropped: the dispatcher reschedules on this error rather
	// than counting a failed attempt (see app.OutboxDispatcher).
	if deferred.Reason == "" {
		t.Fatal("a held message must say why, or the logs cannot explain the delay")
	}
}

func TestQuietHours_PostsNormallyOutsideTheWindow(t *testing.T) {
	chats, message := quietChat(t, minutesAt(23), minutesAt(8))
	inner := &recordingPublisher{}
	publisher := WithQuietHours(inner, chats, common.FixedClock(atMoscow(t, 12)))

	if err := publisher.Publish(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if inner.published != 1 {
		t.Fatal("outside the window the message goes out as usual")
	}
}

func TestQuietHours_DoNothingForAChatThatSetNoWindow(t *testing.T) {
	chats, message := quietChat(t, nil, nil)
	inner := &recordingPublisher{}
	publisher := WithQuietHours(inner, chats, common.FixedClock(atMoscow(t, 3)))

	if err := publisher.Publish(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if inner.published != 1 {
		t.Fatal("a chat with no window is never quiet")
	}
}

// A payload the decorator can't read, or one not addressed to a chat, is
// passed straight through: guessing here would silently swallow messages.
func TestQuietHours_PassesThroughWhatItCannotRead(t *testing.T) {
	chats, _ := quietChat(t, minutesAt(23), minutesAt(8))
	inner := &recordingPublisher{}
	publisher := WithQuietHours(inner, chats, common.FixedClock(atMoscow(t, 3)))

	for _, payload := range []string{`{"not":"a chat"}`, `not json at all`} {
		if err := publisher.Publish(context.Background(), common.OutboxMessage{Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	if inner.published != 2 {
		t.Fatalf("expected both to reach the inner publisher, got %d", inner.published)
	}
}

// The screen states the window in the chat's own zone, and switching it off
// is one tap from the same place.
func TestQuietHoursView_ShowsThePresetsAndTheWayOut(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: "Europe/Moscow", Active: true}

	if err := h.quietHoursView(context.Background(), sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	text := recordedText((*calls)[0])
	if !strings.Contains(text, "Europe/Moscow") {
		t.Fatalf("expected the chat's zone to be named, got %q", text)
	}
	markup, _ := json.Marshal((*calls)[0]["reply_markup"])
	for _, want := range []string{"23:00–08:00", "00:00–07:00", "cfg:quiet:4", "cfg:quiet:-1", "cfg:quiet_silent:on"} {
		if !strings.Contains(string(markup), want) {
			t.Fatalf("expected %q among the choices, got %s", want, markup)
		}
	}
}

func TestQuietHoursSilentDeliveryStaysInItsWindowAndChat(t *testing.T) {
	chats, message := quietChat(t, minutesAt(23), minutesAt(8))
	ctx := context.Background()
	settings, err := chats.Find(ctx, common.ChatID{Value: -1})
	if err != nil || settings == nil {
		t.Fatal("missing chat")
	}
	settings.QuietSilent = true
	if _, err := chats.Save(ctx, *settings); err != nil {
		t.Fatal(err)
	}
	for _, hour := range []int{22, 23, 0, 7, 8} {
		inner := &recordingPublisher{}
		clock := common.FixedClock(atMoscow(t, hour))
		if err := WithQuietHours(inner, chats, clock).Publish(ctx, message); err != nil {
			t.Fatal(err)
		}
		quiet := hour == 23 || hour < 8
		if inner.published != 1 || (inner.silentChat == -1) != quiet || settings.SilentAt(clock.Now()) != quiet {
			t.Fatalf("unexpected silent delivery at hour %d", hour)
		}
	}
	ctx = silentDelivery(ctx, -1)
	for _, tc := range []struct {
		method string
		chat   int64
		want   bool
	}{
		{"sendMessage", -1, true}, {"sendPhoto", -1, true}, {"sendPoll", -1, true}, {"sendAnimation", -1, true},
		{"sendMessage", -2, false}, {"editMessageText", -1, false}, {"stopPoll", -1, false},
	} {
		body := map[string]any{"chat_id": tc.chat}
		got := silentPayload(ctx, tc.method, body).(map[string]any)
		if (got["disable_notification"] == true) != tc.want || body["disable_notification"] != nil {
			t.Errorf("unexpected payload for %s", tc.method)
		}
	}
}

func TestChatRulesCallbacksRequireManagerAndAreIdempotent(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	ctx := context.Background()
	id := common.ChatID{Value: -1}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Locale: common.LocaleRU, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	for _, manager := range []bool{false, true} {
		if manager {
			handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
		}
		for _, setting := range []string{"exact_tiebreak", "quiet_silent"} {
			data := "cfg:" + setting + ":on"
			cb := &CallbackQuery{ID: "test", From: User{ID: 1}, Message: &Message{Chat: Chat{ID: id.Value, Type: "group"}}, Data: &data}
			for range 2 {
				if err := handler.handleCallback(ctx, managementTap(cb)); err != nil {
					t.Fatal(err)
				}
			}
		}
		got, err := chats.Find(ctx, id)
		if err != nil || got == nil || got.QuietSilent != manager || got.ExactTiebreak != manager {
			t.Fatal("incorrect access guard or duplicate toggle")
		}
	}
}

func TestQuietHoursShowCustomValuesAndSaveMidnight(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := t.Context()
	id := common.ChatID{Value: -1}
	start, end := 22*60+15, 6*60+45
	s := chat.Settings{ChatID: id, Locale: common.LocaleRU, Active: true, Timezone: "Europe/Moscow",
		QuietFromMinute: &start, QuietToMinute: &end, QuietSilent: true}
	if _, err := chats.Save(ctx, s); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		s.Locale = locale
		if err := h.quietHoursView(ctx, sendTarget(id, nil), s); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(recordedText((*calls)[len(*calls)-1]), "22:15–06:45") {
			t.Error("custom group window missing from Telegram")
		}
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
	log := &fakeAdminActions{}
	h.AdminActions = log
	data := "cfg:quiet:4"
	cb := &CallbackQuery{ID: "test", From: User{ID: 1}, Message: &Message{Chat: Chat{ID: id.Value, Type: "group"}}, Data: &data}
	for range 2 {
		if err := h.handleCallback(ctx, managementTap(cb)); err != nil {
			t.Fatal(err)
		}
	}
	if len(log.recorded) != 1 {
		t.Fatal("duplicate setting change in history")
	}
	got, err := chats.Find(ctx, id)
	if err != nil || got == nil || !got.QuietHoursSet() || *got.QuietFromMinute != 0 || *got.QuietToMinute != 420 || !got.QuietSilent {
		t.Fatal("midnight preset lost the window or silent delivery")
	}
	for _, offset := range []int{-1, 0, 419, 420} {
		now := atMoscow(t, 0).UTC().Add(time.Duration(offset) * time.Minute)
		if got.SilentAt(now) != (offset >= 0 && offset < 420) {
			t.Errorf("incorrect delivery at minute %d", offset)
		}
	}
}
