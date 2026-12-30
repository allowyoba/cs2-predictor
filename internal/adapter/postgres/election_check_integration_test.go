//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
)

func trackedBallot(t *testing.T, ctx context.Context, repo *pg.ElectionRepository, age time.Duration) election.Ballot {
	t.Helper()
	topic := int64(9)
	b := election.Ballot{ChatID: -883, Year: 2026, Round: 1, TopicID: &topic, Deadline: time.Now().UTC().Add(-age), Candidates: []election.Candidate{
		{UserID: 1, Name: "Same"}, {UserID: 2, Name: "Same"}, {UserID: 3, Name: "Third"},
	}}
	if ok, err := repo.Create(ctx, b); err != nil || !ok {
		t.Fatal("create", err)
	}
	b.PollID, b.MessageID = "annual-check", 18
	token, claimErr := repo.ClaimSend(ctx, b)
	if claimErr != nil || token == "" {
		t.Fatal("claim", claimErr)
	}
	if err := repo.Sent(ctx, b, token); err != nil {
		t.Fatal("publish", err)
	}
	return b
}

func TestAnnualCheckDestinationAndWebhookRace(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	repo := pg.NewElectionRepository(pool)
	b := trackedBallot(t, ctx, repo, 5*time.Minute)
	id := common.ChatID{Value: b.ChatID}
	other := int64(10)
	deny := func(poll string, chat common.ChatID, message int64, topic *int64) {
		t.Helper()
		if got, err := repo.BeginElectionCheck(ctx, poll, chat, message, topic); err != nil || got != nil {
			t.Fatal("unexpected permission to edit", err)
		}
	}
	deny("other", id, b.MessageID, b.TopicID)
	deny(b.PollID, common.ChatID{Value: -884}, b.MessageID, b.TopicID)
	deny(b.PollID, id, 19, b.TopicID)
	deny(b.PollID, id, b.MessageID, nil)
	deny(b.PollID, id, b.MessageID, &other)
	run := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	run("UPDATE annual_election SET deadline=now()-interval '25 hours'")
	deny(b.PollID, id, b.MessageID, b.TopicID)
	run("UPDATE annual_election SET deadline=now()-interval '1 minute'")
	deny(b.PollID, id, b.MessageID, b.TopicID)
	run("UPDATE annual_election SET deadline=now()-interval '5 minutes'")
	ready, err := repo.BeginElectionCheck(ctx, b.PollID, id, b.MessageID, b.TopicID)
	if err != nil || ready == nil {
		t.Fatal("expected due check", err)
	}
	run("UPDATE telegram_chat SET active=false")
	deny(b.PollID, id, b.MessageID, b.TopicID)
	if added, err := repo.CompleteElectionCheck(ctx, *ready, []int{1, 1, 1}); err != nil || added {
		t.Fatal("inactive chat closed by check", err)
	}
	run("UPDATE telegram_chat SET active=true")
	run("UPDATE annual_election SET topic_id=10")
	if added, err := repo.CompleteElectionCheck(ctx, *ready, []int{1, 1, 1}); err != nil || added {
		t.Fatal("moved poll closed by check", err)
	}
	run("UPDATE annual_election SET topic_id=9")
	start := make(chan struct{})
	type outcome struct {
		added  bool
		err    error
		counts []int
	}
	results := make(chan outcome, 2)
	go func() {
		<-start
		counts := []int{1, 2, 3}
		ok, err := repo.CloseBallot(ctx, b.PollID, counts)
		results <- outcome{ok, err, counts}
	}()
	go func() {
		<-start
		counts := []int{3, 2, 1}
		ok, err := repo.CompleteElectionCheck(ctx, *ready, counts)
		results <- outcome{ok, err, counts}
	}()
	close(start)
	a, z := <-results, <-results
	if a.err != nil || z.err != nil || z.added == a.added {
		t.Fatal("expected one successful close", a.err, z.err)
	}
	if z.added {
		a = z
	}
	saved, err := repo.FindByPollID(ctx, b.PollID)
	if err != nil || saved == nil || !saved.Closed || !slices.Equal(saved.Counts, a.counts) {
		t.Fatal("wrong tally after race", err)
	}
	deny(b.PollID, id, b.MessageID, b.TopicID)
}

func TestAnnualClosureFromTelegramEditThroughRunoff(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	repo := pg.NewElectionRepository(pool)
	o, chats := pg.NewOutbox(pool), pg.NewChatRepository(pool)
	b := trackedBallot(t, ctx, repo, 10*time.Minute)
	events, err := o.Pending(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Type != "telegram.annual-election-check" {
		t.Fatal("missing scheduled annual check", err)
	}
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	overdue := func() float64 {
		t.Helper()
		sampler.Sample(ctx)
		if _, ok := sampler.DeliveryHealth(); !ok {
			t.Fatal("sampler failed")
		}
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, family := range families {
			if family.GetName() == "bot_database_state" {
				for _, m := range family.Metric {
					if m.GetLabel()[0].GetValue() == "annual_election_overdue" {
						return m.GetGauge().GetValue()
					}
				}
			}
		}
		t.Fatal("missing overdue metric")
		return 0
	}
	if overdue() != 1 {
		t.Fatal("missing overdue ballot")
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Chat    int64                   `json:"chat_id"`
			Message int64                   `json:"message_id"`
			Markup  telegram.InlineKeyboard `json:"reply_markup"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Chat != b.ChatID || req.Message != b.MessageID {
			t.Error("wrong ballot target")
		}
		switch calls.Add(1) {
		case 1:
			if r.URL.Path != "/bot-test/stopPoll" {
				t.Error("expected stopPoll")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":"annual-check","is_closed":true,"is_anonymous":true,"total_voter_count":5,"options":[]}}`)
		case 2:
			if r.URL.Path != "/bot-test/editMessageReplyMarkup" || len(req.Markup.InlineKeyboard) != 1 {
				t.Error("missing recovery action")
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":18,"message_thread_id":9,"chat":{"type":"supergroup","id":-883},"edit_date":%d,
			 "poll":{"type":"regular","id":"annual-check","question":"🏆 Игрок года · 2026","is_closed":true,"is_anonymous":true,"allows_multiple_answers":false,
			 "total_voter_count":5,"options":[{"text":"C · Third","voter_count":2},{"text":"A · Same","voter_count":2},{"text":"B · Same","voter_count":1}]}}}`, b.Deadline.Unix()+160)
		case 3:
			if r.URL.Path != "/bot-test/editMessageReplyMarkup" || len(req.Markup.InlineKeyboard) != 0 {
				t.Error("expected cleanup")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		default:
			t.Error("unexpected Telegram request")
		}
	}))
	defer server.Close()
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	client := telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client())
	check := &telegram.SurveyCheckPublisher{Client: client, Chats: chats, Texts: texts, Elections: repo, Store: o}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	lock := pg.NewClusterLock(pool)
	dispatch := &app.OutboxDispatcher{Outbox: o, Lock: lock, BatchSize: 10, Log: logger, Metrics: app.NewMetrics(prometheus.NewRegistry()), Publishers: []common.OutboxPublisher{check}}
	service := &app.ElectionService{Active: chats, Chats: chats, Store: repo, Lock: lock, Outbox: o, Clock: common.FixedClock(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)), Log: logger,
		RunTx: func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) }}
	service.Dispatch(ctx)
	dispatch.Dispatch(ctx)
	if err := check.Publish(ctx, events[0]); err != nil || calls.Load() != 3 {
		t.Fatal("duplicate verification", err)
	}
	if overdue() != 0 {
		t.Fatal("closed ballot still overdue")
	}
	service.Dispatch(ctx)
	saved, err := repo.Find(ctx, b.ChatID, b.Year, 1)
	if err != nil || saved == nil || !saved.Closed || !saved.Finished || saved.WinnerID != nil || !slices.Equal(saved.Counts, []int{2, 1, 2}) {
		t.Fatal("wrong final tally", err)
	}
	next, err := repo.Find(ctx, b.ChatID, b.Year, 2)
	if err != nil || next == nil || next.Closed || next.Finished || next.PollID != "" || next.TopicID == nil || *next.TopicID != *b.TopicID || len(next.Candidates) != 2 || next.Candidates[0].UserID != 1 || next.Candidates[1].UserID != 3 {
		t.Fatal("incorrect runoff", err)
	}
	var clean bool
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM outbox_event WHERE event_type='telegram.player-year')=1
	AND NOT EXISTS(SELECT 1 FROM prediction_vote) AND NOT EXISTS(SELECT 1 FROM telegram_user)
	AND NOT EXISTS(SELECT 1 FROM settings_survey_poll)`).Scan(&clean); err != nil || !clean {
		t.Fatal("unexpected state after runoff", err)
	}
}
