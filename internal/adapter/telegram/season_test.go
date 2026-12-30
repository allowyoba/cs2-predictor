package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type competitionStats struct {
	playerDayFake
	views int
	month scoring.LeagueTable
	week  scoring.WeekReport
}

func (s *competitionStats) League(context.Context, common.ChatID, common.UserID, time.Time, int) (scoring.LeagueTable, error) {
	s.views++
	return s.month, nil
}
func (s *competitionStats) Week(context.Context, common.ChatID, common.UserID, time.Time, int) (scoring.WeekReport, error) {
	s.views++
	return s.week, nil
}

func TestLeaguePrivateAndMenuAccess(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	user, id := common.UserID{Value: 42}, common.ChatID{Value: -1000000001123}
	now := time.Now()
	h.Clock = common.FixedClock(now)
	group := chat.Settings{ChatID: id, Title: "A & B", Timezone: "UTC", Active: true}
	chats.settings[id.Value] = group
	roles := membershipByGroup{id: chat.RoleMember}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	me := scoring.LeaguePlayer{Name: "A < B", Level: scoring.Bronze, Next: scoring.Silver, Played: 5, Available: 6, Correct: 4, Place: 1}
	store := &competitionStats{
		month: scoring.LeagueTable{Month: now, Qualified: 2, Participants: 3, Mine: me, Earlier: true, Complete: true, Leaders: []scoring.LeaguePlayer{me}},
		week:  scoring.WeekReport{Start: now, End: now.AddDate(0, 0, 7), Predictions: 5, Correct: 4, Games: 2, Streak: 3, Upsets: 1},
	}
	store.groups = []common.ChatID{id}
	h.Scoring = store
	open := func(data string) string {
		t.Helper()
		view, err := h.Menu(t.Context(), user, common.LocaleEN, common.MenuAction{Callback: data})
		if err != nil || len(view.Messages) == 0 {
			t.Fatalf("missing private view: %v", err)
		}
		var row struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(view.Messages[0], &row); err != nil {
			t.Fatal(err)
		}
		return row.Text
	}
	if text := open("cup:month"); !strings.Contains(text, "A &lt; B") || !strings.Contains(text, "Silver") || strings.Contains(text, "Place 1") {
		t.Fatal("league summary")
	}
	if text := open(seasonRoute("p", "week", id, 0)); !strings.Contains(text, "Weekly champion") || !strings.Contains(text, "5/5") {
		t.Fatal("weekly badge")
	}
	if len(*calls) != 0 {
		t.Fatal("Mini App caused a message")
	}
	if err := h.seasonScreen(t.Context(), sendTarget(id, nil), user, common.LocaleEN, "cup:month"); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("group exposure")
	}
	for _, invalid := range []string{"cup:month:1:0", "cup:week:-1:-5", "cup:month:bad", "cup:week:-1:888888:p", "cup:week:-1:0:dzz", "cup:week:-1:0:n"} {
		if text := open(invalid); strings.Contains(text, "Silver") || strings.Contains(text, "champion") {
			t.Fatal("malformed route")
		}
	}
	for origin, back := range map[string]string{"p": dashboardRoute("profile", id), "d7": playerCallback(id, 7)} {
		v, e := h.Menu(t.Context(), user, common.LocaleEN, common.MenuAction{Callback: seasonRoute(origin, "month", id, 0)})
		if e != nil || len(v.Messages) != 1 || !strings.Contains(string(v.Messages[0]), back) || !strings.Contains(string(v.Messages[0]), seasonRoute(origin, "month", id, 1)) {
			t.Fatal("league navigation")
		}
	}
	store.month.Mine.User = common.UserID{Value: 99}
	store.month.Mine.Place = 6
	if !strings.Contains(open("cup:month"), "Place 6") {
		t.Fatal("missing personal position")
	}
	roles[id] = chat.RoleLeft
	if text := open(seasonRoute("p", "month", id, 0)); strings.Contains(text, "Silver") || store.views != 5 {
		t.Fatal("membership not checked")
	}
	view := h.weekView(group, common.LocaleRU, store.week, 1)
	if !strings.Contains(view.text, "Мастер недели") || view.scene.Score != "5/5" {
		t.Fatal("RU content or card")
	}
	for _, row := range h.seasonActions(common.LocaleRU, "d7", id, "week", view) {
		for _, b := range row {
			if b.CallbackData == nil || len(*b.CallbackData) > callbackDataLimit {
				t.Fatal("invalid callback")
			}
		}
	}
}

type progressStats struct {
	playerDayFake
	records scoring.PlayerRecords
	reads   int
}

func (s *progressStats) PlayerProgress(context.Context, *common.ChatID, common.UserID, competition.GameCode, time.Time) (scoring.PlayerProgress, error) {
	s.reads++
	return scoring.PlayerProgress{Records: s.records, Timezone: "UTC"}, nil
}

func TestRecordsHavePrivateShareAndRecheckAccess(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	user, id := common.UserID{Value: 42}, common.ChatID{Value: -8001}
	h.Clock = common.FixedClock(time.Now())
	group := chat.Settings{ChatID: id, Title: "Private & Group", Timezone: "UTC", Active: true}
	chats.settings[id.Value] = group
	roles := membershipByGroup{id: chat.RoleMember}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	store := &progressStats{records: scoring.PlayerRecords{BestDay: "2026-03-29", BestPoints: 11, Predictions: 20, ActiveDays: 4, LongestRun: 6, ExactRun: 2}}
	store.groups = []common.ChatID{id}
	h.Scoring = store
	h.Cards = &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
	view, err := h.Menu(t.Context(), user, common.LocaleEN, common.MenuAction{Callback: "cup:records"})
	if err != nil || len(view.Messages) != 1 || !strings.Contains(string(view.Messages[0]), "data:image/png") || len(*calls) != 0 {
		t.Fatalf("private preview: %v", err)
	}
	share := seasonRoute("p", "share", id, 0)
	if err := h.seasonScreen(t.Context(), sendTarget(id, nil), user, common.LocaleRU, share); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("group share")
	}
	h.Cards = nil
	target := sendTarget(common.ChatID(user), nil)
	if err := h.seasonScreen(t.Context(), target, user, common.LocaleRU, share); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatal("share should be one private send")
	}
	msg := (*calls)[0]
	text, _ := msg["text"].(string)
	if msg["chat_id"] != float64(user.Value) || msg["reply_markup"] != nil || strings.Contains(text, "Private") || !strings.Contains(text, "29.03.2026") {
		t.Fatal("forward must not expose group or controls")
	}
	roles[id] = chat.RoleLeft
	if err := h.seasonScreen(t.Context(), target, user, common.LocaleEN, share); err != nil || store.reads != 2 {
		t.Fatal("share reused stale permission")
	}
}
