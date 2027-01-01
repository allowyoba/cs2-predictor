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
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type scheduleStub struct {
	fakeScoring
	board common.TopicSchedule
	items []scoring.PendingPoll
}

func (s *scheduleStub) TopicSchedule(context.Context, int64, int64) (common.TopicSchedule, error) {
	return s.board, nil
}
func (s *scheduleStub) SaveTopicSchedule(_ context.Context, b common.TopicSchedule, _ time.Time) error {
	s.board = b
	return nil
}
func (s *scheduleStub) DueTopicSchedules(_ context.Context, now time.Time) ([]common.TopicSchedule, error) {
	until := now.Add(time.Minute)
	s.board.LeaseUntil = &until
	return []common.TopicSchedule{s.board}, nil
}
func (s *scheduleStub) Execute(ctx context.Context, _ string, action func(context.Context) error) (bool, error) {
	return true, action(ctx)
}
func (s *scheduleStub) TopicPolls(context.Context, common.ChatID, time.Time, int64) ([]scoring.PendingPoll, error) {
	return s.items, nil
}

func TestSharedScheduleStaysInTopic(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.BotUsername = "test_bot"
	id := common.ChatID{Value: -1000000001123}
	a, b := int64(17), int64(18)
	now := time.Date(2026, time.December, 22, 22, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	s := chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, Timezone: "Europe/Moscow"}
	chats.settings[id.Value] = s
	stub := &scheduleStub{board: common.TopicSchedule{PublishedPost: postTarget(id.Value, &a, "topic-schedule")}, items: []scoring.PendingPoll{
		{ChatID: id, TopicID: &a, MessageID: 12, First: "A & B", Second: "C", ClosesAt: now.Add(time.Hour)},
		{ChatID: id, TopicID: &b, MessageID: 13, First: "Elsewhere", Second: "C", ClosesAt: now.Add(time.Hour)},
		{ChatID: id, TopicID: &a, MessageID: 14, First: "Expired", Second: "A", ClosesAt: now},
		{ChatID: common.ChatID{Value: -1}, TopicID: &a, MessageID: 15, First: "Foreign", Second: "C", ClosesAt: now.Add(time.Hour)},
	}}
	h.Scoring, h.Schedules, h.ScheduleLock = stub, stub, stub
	msg := &Message{Chat: Chat{ID: id.Value, Type: "supergroup"}, From: &User{ID: 99}, MessageThreadID: &a}
	command := func(text string) error { return h.manageSchedule(t.Context(), msg, s, text) }
	if !h.scheduleCommand("/schedule@test_bot off") || h.scheduleCommand("/schedule@other") || h.scheduleCommand("/scheduleX") {
		t.Fatal("command routing")
	}
	if !errors.Is(command("/schedule"), chat.ErrAccessDenied) || len(*calls) != 0 {
		t.Fatal("member started a board")
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	if err := command("/schedule"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || !stub.board.Enabled || stub.board.MessageID != 1 || (*calls)[0]["message_thread_id"] != float64(17) {
		t.Fatal("board missing or wrong thread")
	}
	raw, _ := json.Marshal((*calls)[0])
	for _, part := range []string{"23.12 02:00", "/17/12", "player_", "stats_", "admin_", "schedule:refresh"} {
		if !strings.Contains(string(raw), part) {
			t.Fatalf("missing field %q", part)
		}
	}
	for _, part := range []string{"Foreign", "Elsewhere", "Expired"} {
		if strings.Contains(string(raw), part) {
			t.Fatal("wrong poll shown")
		}
	}
	h.RefreshSchedules(t.Context())
	if len(*calls) != 1 {
		t.Fatal("unchanged list edited")
	}
	stub.items = nil
	h.RefreshSchedules(t.Context())
	if len(*calls) != 2 || (*calls)[1]["__method"] != "editMessageText" || (*calls)[1]["message_id"] != float64(1) {
		t.Fatal("missed edit or duplicate")
	}
	if err := command("/schedule off"); err != nil || stub.board.Enabled {
		t.Fatal("schedule not stopped")
	}
	h.RefreshSchedules(t.Context())
	if len(*calls) != 3 {
		t.Fatal("disabled schedule was republished")
	}
}
func TestScheduleDoesNotRecreateDeletedMessageInBackground(t *testing.T) {
	count := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++
		if !strings.HasSuffix(r.URL.Path, "/editMessageText") {
			t.Error("unexpected send")
		}
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`))
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -8}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN}
	stub := &scheduleStub{board: common.TopicSchedule{PublishedPost: common.PublishedPost{ChatID: id.Value, MessageID: 7}, Enabled: true}}
	h.Scoring, h.Schedules, h.ScheduleLock = stub, stub, stub
	h.RefreshSchedules(t.Context())
	if count != 1 || stub.board.Enabled {
		t.Fatal("deleted schedule still active")
	}
}

func TestScheduleRejectsStaleLeaseBeforeTelegram(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	now := time.Now()
	h.Clock = common.FixedClock(now)
	id := common.ChatID{Value: -8}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN}
	due := now.Add(time.Minute)
	board := common.TopicSchedule{PublishedPost: common.PublishedPost{ChatID: id.Value, MessageID: 7}, Enabled: true, LeaseUntil: &due}
	stub := &scheduleStub{board: board}
	h.Scoring, h.Schedules, h.ScheduleLock = stub, stub, stub
	for _, until := range []time.Time{now, due.Add(-time.Second)} {
		board.LeaseUntil = &until
		if err := h.updateSchedule(t.Context(), board, false, false); !errors.Is(err, errScheduleExpired) {
			t.Fatal("stale lease allowed", err)
		}
	}
	if len(*calls) != 0 {
		t.Fatal("stale worker edited Telegram")
	}
}
