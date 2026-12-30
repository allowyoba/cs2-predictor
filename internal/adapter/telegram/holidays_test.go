package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestHolidayPublisherRechecksPreferencesExpiryAndQuietHours(t *testing.T) {
	for _, tc := range []struct {
		name, date, locale string
		on, inactive       bool
		quiet, silent      bool
		want               int
	}{
		{name: "russian", date: "2027-01-01", on: true, want: 1},
		{name: "english", date: "2027-01-01", locale: "en", on: true, want: 1},
		{name: "opted out in queue", date: "2027-01-01"},
		{name: "expired", date: "2026-01-01", on: true},
		{name: "inactive", date: "2027-01-01", on: true, inactive: true},
		{name: "quiet", date: "2027-01-01", on: true, quiet: true},
		{name: "quiet silent", date: "2027-01-01", on: true, quiet: true, silent: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			chats := newFakeChats()
			id, topic := common.ChatID{Value: -1}, int64(17)
			settings := chat.Settings{ChatID: id, Active: !tc.inactive, Locale: common.LocaleRU, Timezone: "Europe/Moscow", DefaultTopicID: &topic, QuietSilent: tc.silent}
			if tc.locale == "en" {
				settings.Locale = common.LocaleEN
			}
			if tc.quiet {
				settings.QuietFromMinute, settings.QuietToMinute = minutesAt(9), minutesAt(11)
			}
			chats.settings[id.Value] = settings
			if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatHolidayNewYear), tc.on); err != nil {
				t.Fatal(err)
			}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				text, _ := payload["text"].(string)
				if !strings.HasSuffix(r.URL.Path, "/sendMessage") || payload["message_thread_id"] != float64(topic) || text == "" {
					t.Errorf("unexpected delivery: %v", payload)
				}
				if tc.locale == "en" && !strings.Contains(text, "Happy New Year") || tc.locale != "en" && !strings.Contains(text, "С Новым годом") {
					t.Errorf("wrong locale: %s", text)
				}
				if tc.silent && payload["disable_notification"] != true {
					t.Error("quiet delivery was not silent")
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
			}))
			defer server.Close()
			texts, err := LoadTexts()
			if err != nil {
				t.Fatal(err)
			}
			clock := common.FixedClock(time.Date(2027, 1, 1, 7, 0, 0, 0, time.UTC))
			p := &HolidayPublisher{Client: NewClient(Config{BaseURL: server.URL, Token: "test"}, server.Client()), Chats: chats, Switches: chats, Texts: texts, Clock: clock}
			raw, err := json.Marshal(common.HolidayGreeting{ChatID: id.Value, Kind: common.ChatHolidayNewYear, Date: tc.date})
			if err != nil {
				t.Fatal(err)
			}
			err = WithQuietHours(p, chats, clock).Publish(ctx, common.OutboxMessage{Type: common.HolidayGreetingEvent, Payload: string(raw)})
			var deferred *common.DeferredError
			if tc.quiet && !tc.silent {
				if !errors.As(err, &deferred) {
					t.Fatalf("expected quiet hours deferral: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if calls != tc.want {
				t.Fatalf("calls=%d, want %d", calls, tc.want)
			}
		})
	}
}
