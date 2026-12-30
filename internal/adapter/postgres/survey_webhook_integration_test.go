//go:build integration

package postgres_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestAnonymousSurveyWebhookToTopic(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	outbox, chats := pg.NewOutbox(pool), pg.NewChatRepository(pool)
	id := common.ChatID{Value: -883}
	const survey = "vote-test"
	const payload = `{"messageId":18,"topic":9,"question":"Choose","options":["A","B"],"multiple":true}`
	if err := outbox.TrackSettingsSurvey(ctx, survey, id, []byte(payload)); err != nil {
		t.Fatal(err)
	}
	clock := common.FixedClock(time.Now())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	updates := &telegram.UpdateHandler{
		Dedup: pg.NewUpdateDeduplicator(pool), Outbox: outbox, Log: log, Clock: clock,
		Predictions: prediction.NewService(pg.NewPredictionRepository(pool), nil, clock),
	}
	webhook := telegram.NewWebhookHandler(telegram.Config{WebhookSecret: "test"}, updates)
	post := func(seq int, anonymous, closed, multiple bool, a, b int) {
		t.Helper()
		body := fmt.Sprintf(`{"update_id":%d,"poll":{"id":"vote-test","is_anonymous":%t,"is_closed":%t,"allows_multiple_answers":%t,"total_voter_count":3,"options":[{"text":"A","voter_count":%d},{"text":"B","voter_count":%d}]}}`, seq, anonymous, closed, multiple, a, b)
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "test")
		rw := httptest.NewRecorder()
		webhook.ServeHTTP(rw, req)
		if rw.Code != http.StatusNoContent {
			t.Fatalf("update %d: unexpected status %d", seq, rw.Code)
		}
	}
	report := func() common.SurveyReport {
		t.Helper()
		reports, err := outbox.SurveyReports(ctx, id, 1, 0)
		if err != nil || len(reports) != 1 {
			t.Fatalf("survey reports: %d, %v", len(reports), err)
		}
		return reports[0]
	}
	post(1, false, true, true, 2, 3)
	if s := report(); s.Completed || s.OpenUpdateSeen || s.ClosureIssue != "" {
		t.Fatal("non-anonymous poll reached settings")
	}
	post(2, true, false, true, 0, 0)
	post(3, true, false, true, 2, 3)
	post(4, true, true, true, 0, 0)
	if s := report(); !s.OpenUpdateSeen || s.Completed || s.ClosureIssue != "totals" {
		t.Fatal("missing open or incomplete update evidence")
	}
	post(5, true, true, false, 1, 2)
	if s := report(); s.Completed || s.ClosureIssue != "mode" {
		t.Fatal("incorrect choice mode accepted")
	}
	var empty bool
	if err := pool.QueryRow(ctx, `SELECT NOT payload ?| ARRAY['counts','totalVoters','countsSource']
      AND NOT EXISTS (SELECT 1 FROM outbox_event) FROM settings_survey_poll WHERE poll_id=$1`, survey).Scan(&empty); err != nil || !empty {
		t.Fatal("unconfirmed votes persisted", err)
	}
	post(6, true, true, true, 2, 3)
	post(6, true, true, true, 2, 3)
	post(7, true, true, true, 3, 2)
	events, err := outbox.Pending(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Type != "telegram.settings-survey-result" {
		t.Fatal("expected one summary", err)
	}

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent struct {
			Chat  int64  `json:"chat_id"`
			Topic int64  `json:"message_thread_id"`
			Text  string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent.Chat != id.Value || sent.Topic != 9 || r.URL.Path != "/bot-test/sendMessage" {
			t.Error("summary reached the wrong destination")
		}
		for _, value := range []string{"Проголосовали — 3", "A · 2", "B · 3"} {
			if !strings.Contains(sent.Text, value) {
				t.Error("summary lost a verified total")
			}
		}
		calls.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":19}}`)
	}))
	defer server.Close()
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	publisher := &telegram.SettingsSurveyPublisher{
		Client: telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client()),
		Store:  outbox, Chats: chats, Texts: texts,
	}
	dispatcher := &app.OutboxDispatcher{
		Outbox: outbox, Lock: pg.NewClusterLock(pool), BatchSize: 10, Log: log,
		Publishers: []common.OutboxPublisher{telegram.WithQuietHours(publisher, chats, clock)}, Metrics: app.NewMetrics(prometheus.NewRegistry()),
	}
	dispatcher.Dispatch(ctx)
	if err := publisher.Publish(ctx, events[0]); err != nil {
		t.Fatal(err)
	}
	if s := report(); !s.Completed || !s.Delivered || s.ClosureIssue != "" || s.ResultMessageID != 19 || calls.Load() != 1 {
		t.Fatal("missing receipt or duplicate delivery")
	}
	var clean bool
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM outbox_event WHERE published_at IS NOT NULL)=1
        AND NOT EXISTS(SELECT 1 FROM prediction_vote) AND NOT EXISTS(SELECT 1 FROM match_poll)
        AND NOT EXISTS(SELECT 1 FROM telegram_user)`).Scan(&clean); err != nil || !clean {
		t.Fatal("unconfirmed outbox delivery or personal vote created", err)
	}
}
