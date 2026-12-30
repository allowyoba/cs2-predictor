package telegram

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type sampleActivity struct {
	stats scoring.Activity
	calls int
}

func (a *sampleActivity) Activity() (scoring.Activity, bool) { a.calls++; return a.stats, true }

func TestActivityIsRootOnlyAndPrivate(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	user := common.UserID{Value: 42}
	sample := &sampleActivity{stats: scoring.Activity{At: h.Clock.Now(), Windows: [3]scoring.ActivityWindow{
		{Days: 1, Players: 2, Predictions: 3, Eligible: 4, Returned: 1},
		{Days: 7, Eligible: 2, Returned: 1}, {Days: 30},
	}}}
	h.Activity = sample
	target := sendTarget(common.ChatID(user), nil)
	if err := h.activityView(t.Context(), target, user, common.LocaleEN); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("ordinary participant read activity")
	}
	h.TeamMatchOperatorChatIDs = []int64{user.Value}
	if err := h.activityView(t.Context(), sendTarget(common.ChatID{Value: -10}, nil), user, common.LocaleRU); !errors.Is(err, chat.ErrAccessDenied) || sample.calls != 0 {
		t.Fatal("activity available in group")
	}
	for _, locale := range []common.LocaleCode{common.LocaleEN, common.LocaleRU} {
		if err := h.activityView(t.Context(), target, user, locale); err != nil {
			t.Fatal(err)
		}
		text := (*calls)[len(*calls)-1]["text"].(string)
		for _, want := range []string{"D1 · 1 / 4 · 25%", "D7 · 1 / 2 · 50%", "D30 · —"} {
			if !strings.Contains(text, want) {
				t.Fatal("incorrect return denominator")
			}
		}
	}
	sample.stats.At = sample.stats.At.Add(-2 * time.Hour)
	if err := h.activityView(t.Context(), target, user, common.LocaleEN); err != nil {
		t.Fatal(err)
	}
	if strings.Contains((*calls)[len(*calls)-1]["text"].(string), "D30") {
		t.Fatal("stale activity shown as current")
	}
}

func TestReminderKeepsDirectLinkAndOpensPrivateDay(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	user := common.UserID{Value: 42}
	id := common.ChatID{Value: -1000000000883}
	chatRole := membershipByGroup{id: chat.RoleMember}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Title: "Group"}
	h.Authorization = chat.NewAuthorizationService(chats, chatRole)
	reader := &playerDayFake{groups: []common.ChatID{id}}
	h.Scoring = reader
	reg := prometheus.NewRegistry()
	metrics := app.NewMetrics(reg)
	h.Metrics = metrics
	dest := prediction.ReminderTarget{ChatID: id, ClosesAt: h.Clock.Now().Add(20 * time.Minute), Link: "https://t.me/c/883/17/42"}
	fresh := dest
	fresh.FirstTeam, fresh.SecondTeam, fresh.ChatTitle = "First & Co", "Second", "Current <group>"
	store := &reminderTargets{next: []prediction.ReminderTarget{dest, fresh}}
	publisher := pollReminderPublisher{client: h.Client, chats: chats, texts: h.Texts, store: store, clock: h.Clock, lead: 30 * time.Minute, authorization: h.Authorization}
	payload, _ := json.Marshal(common.PollReminderNotification{UserID: user.Value, FirstTeam: "Alpha", SecondTeam: "Beta"})
	if err := publisher.Publish(t.Context(), common.OutboxMessage{AggregateID: common.NewPollID().Value.String(), OccurredAt: h.Clock.Now(), Payload: string(payload)}); err != nil {
		t.Fatal(err)
	}
	text := recordedText((*calls)[0])
	if strings.Contains(text, "Alpha") || !strings.Contains(text, "Current &lt;group&gt;") || !strings.Contains(text, "First &amp; Co") || !strings.Contains(text, "Second") {
		t.Fatal("reminder used stale or unescaped labels")
	}
	data := "pstats:reminder:" + strconv.FormatInt(id.Value, 36)
	body, _ := json.Marshal((*calls)[0]["reply_markup"])
	if !strings.Contains(string(body), dest.Link) || !strings.Contains(string(body), data) {
		t.Fatal("missing reminder action")
	}
	cb := &CallbackQuery{ID: "test", From: User{ID: user.Value}, Message: &Message{Chat: Chat{ID: user.Value, Type: "private"}, MessageID: 23}, Data: &data}
	if err := h.handleCallback(t.Context(), cb); err != nil || reader.reads != 1 {
		t.Fatal("day not opened")
	}
	if (*calls)[1]["__method"] != "sendMessage" {
		t.Fatal("original reminder was overwritten")
	}
	if testutil.ToFloat64(metrics.Navigation.WithLabelValues("private", "reminder", "ok")) != 1 {
		t.Fatal("missing explicit open")
	}
	chatRole[id] = chat.RoleLeft
	if err := h.handleCallback(t.Context(), cb); err != nil || reader.reads != 1 {
		t.Fatal("membership not rechecked")
	}
	if testutil.ToFloat64(metrics.Navigation.WithLabelValues("private", "reminder", "ok")) != 1 ||
		testutil.ToFloat64(metrics.Navigation.WithLabelValues("private", "reminder", "denied")) != 1 {
		t.Fatal("lost access counted as another successful open")
	}
	h.recordNavigation(nil, "group", "not_a_route:private", newValidationError("invalid"))
	h.recordNavigation(nil, "private", "me:day:secret", chat.ErrAccessDenied)
	metrics.RecordNavigation("private", "anything", "sensitive")
	for _, labels := range [][]string{{"group", "other", "invalid"}, {"private", "day", "denied"}, {"private", "other", "error"}} {
		if testutil.ToFloat64(metrics.Navigation.WithLabelValues(labels...)) != 1 {
			t.Fatal("unsafe or lost category")
		}
	}
}
