package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"strings"
	"testing"
)

func TestSortedLeaderboardCallbacksKeepPageGameAndScope(t *testing.T) {
	periods := []scoring.StatsPeriod{scoring.AllTime().ForGame(competition.GameDota2), scoring.ForMonth(2026, 11).ForGame(competition.GameCS2), scoring.ForEvent(common.NewEventID())}
	for _, period := range periods {
		for _, order := range []scoring.StandingOrder{scoring.OrderPoints, scoring.OrderAccuracy, scoring.OrderMedals, scoring.OrderPredictions} {
			data := leaderboardPageData(period, 99, "g:stats", order)
			unscoped := data
			scoped := chatScope(common.ChatID{Value: -1997852516352}).prefix() + data
			if len(scoped) > callbackDataLimit {
				t.Fatalf("callback too long: %s (%d)", scoped, len(scoped))
			}
			plain, parsed := splitOrder(unscoped)
			_, game := splitGame(plain)
			if parsed != order || game != period.Game {
				t.Fatalf("sort/game roundtrip: %s %s %s", data, parsed, game)
			}
		}
	}
}
func TestSortedLeaderboardDispatchSortsBeforePagination(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -1}
	settings := chat.Settings{ChatID: id, Locale: common.LocaleRU, Timezone: "UTC", Active: true}
	_, _ = chats.Save(context.Background(), settings)
	rows := make([]scoring.UserStanding, 12)
	for i := range rows {
		rows[i] = scoring.UserStanding{UserID: common.UserID{Value: int64(i + 1)}, DisplayName: "Lower", Rank: i + 1, Points: 100 - i, Predictions: 100, CorrectPredictions: i}
	}
	rows[11].DisplayName = "BestAccuracy"
	h.Scoring = &dataScoring{leaderboard: rows}
	data := "rank:p:a:0:sa"
	cb := &CallbackQuery{ID: "sort", From: User{ID: 99}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := h.handleCallback(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastText(*calls), "BestAccuracy") {
		t.Fatal("sorted only a page instead of full leaderboard")
	}
	callbacks, _ := findKeyboardButtons(*calls)
	hasNext := false
	for _, callback := range callbacks {
		_, plain := splitCallbackScope(callback)
		if plain == "rank:p:a:1:sa" {
			hasNext = true
		}
	}
	if !hasNext {
		t.Fatalf("pagination lost sort: %v", callbacks)
	}
	if rows[11].Rank != 12 {
		t.Fatal("source rank mutated")
	}
}

func TestStatsSampleFilterAndCompactControls(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: "UTC", Active: true}
	_, _ = chats.Save(context.Background(), settings)
	h.Scoring = &dataScoring{leaderboard: []scoring.UserStanding{
		{UserID: common.UserID{Value: 1}, DisplayName: "TinySample", Rank: 1, Points: 1, Predictions: 1, CorrectPredictions: 1},
		{UserID: common.UserID{Value: 2}, DisplayName: "Qualified", Rank: 2, Points: 10, Predictions: 25, CorrectPredictions: 20},
	}}
	data := "rank:p:a:0:sa2"
	cb := &CallbackQuery{ID: "sample", From: User{ID: 2}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := h.handleCallback(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	text := lastText(*calls)
	if strings.Contains(text, "TinySample") || !strings.Contains(text, "20/25") {
		t.Fatalf("sample/denominator: %s", text)
	}
	callbacks, _ := findKeyboardButtons(*calls)
	found := false
	for _, value := range callbacks {
		_, plain := splitCallbackScope(value)
		if plain == "rank:x:a:0:sa2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("compact filter loses sample: %v", callbacks)
	}
	for _, order := range []scoring.StandingOrder{scoring.OrderPoints, scoring.OrderAccuracy, scoring.OrderMedals, scoring.OrderPredictions} {
		data := sampleCallback(leaderboardPageData(scoring.ForEvent(common.NewEventID()), 99, "rank:events:0", order), true)
		if len(chatScope(common.ChatID{Value: -1997852516352}).prefix()+data) > callbackDataLimit {
			t.Fatal("sample callback exceeds Telegram limit")
		}
	}
}
