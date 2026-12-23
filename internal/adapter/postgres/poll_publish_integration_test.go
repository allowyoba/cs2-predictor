//go:build integration

package postgres_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/adapter/telegram"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

func TestPublishManagedPollWithPostgresEnrichment(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	chatID := common.ChatID{Value: -1203}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleEN, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: "managed-publish-event", Name: "Cup",
		Game: competition.GameCS2, Provider: "PANDASCORE", Status: competition.EventRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	start := now.Add(time.Hour)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "74815",
		ScheduledAt: &start, Status: competition.MatchNotStarted, Format: format,
		FirstTeam:  &competition.Team{ID: common.NewTeamID(), ExternalID: "1001", Name: "A"},
		SecondTeam: &competition.Team{ID: common.NewTeamID(), ExternalID: "1002", Name: "B"},
	})
	if err != nil {
		t.Fatal(err)
	}
	prior := match
	prior.ID, prior.ExternalID = common.NewMatchID(), "earlier"
	played := now.Add(-time.Hour)
	prior.ScheduledAt, prior.Status = &played, competition.MatchFinished
	prior.Score = &competition.MatchScore{First: 2, Second: 1}
	if _, err := catalog.SaveMatch(ctx, prior); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot-test/sendPoll" {
			t.Errorf("unexpected Telegram request: %s", r.URL.Path)
		}
		var body struct {
			Description string `json:"description"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if !strings.Contains(body.Description, "1–0 · 0–1") || !strings.Contains(body.Description, "H2H: 1–0") {
			t.Error("poll omitted local form or head-to-head")
		}
		calls.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":123,"poll":{"id":"managed"}}}`)
	}))
	defer server.Close()
	client := telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client())
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	gateway := telegram.NewPollGateway(client, catalog, chats, texts, slog.Default(), telegram.PollEnrichmentSources{Rankings: pg.NewEnrichmentRepository(pool)})
	gateway.SerialReads, gateway.PinsQueued = pg.InTransaction, true
	service := prediction.NewService(polls, gateway, common.FixedClock(now))
	first, created, err := service.Ensure(ctx, match, chatID, nil)
	if err != nil || !created || !first.BotManagedDeadline || first.TelegramMessageID == nil || *first.TelegramMessageID != 123 {
		t.Fatalf("managed poll not published: %+v, created=%t, err=%v", first, created, err)
	}
	second, created, err := service.Ensure(ctx, match, chatID, nil)
	if err != nil || created || second.ID != first.ID || calls.Load() != 1 {
		t.Fatalf("retry sent a duplicate: %+v, created=%t, calls=%d, err=%v", second, created, calls.Load(), err)
	}
}
