//go:build integration

package postgres_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestNativeVoteInbox(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewPredictionRepository(pool)
	deadline := m.ScheduledAt.Truncate(time.Microsecond)
	before := deadline.Add(-time.Millisecond)
	const id = "inbox-test"
	gateway := earlyVoteGateway{send: func() (prediction.SentPoll, error) {
		return prediction.SentPoll{PollID: id, MessageID: 14}, nil
	}}
	service := prediction.NewService(repo, gateway, common.FixedClock(before))
	poll, err := service.Create(ctx, m, common.ChatID{Value: -883}, nil)
	if err != nil {
		t.Fatal(err)
	}
	inbox := func(bot int64, when time.Time) *telegram.UpdateHandler {
		return &telegram.UpdateHandler{BotID: bot, Clock: common.FixedClock(when), VoteInbox: prediction.NewService(pg.NewPredictionRepository(pool), nil, common.FixedClock(when))}
	}
	update := func(seq int64, options ...int) telegram.Update {
		return telegram.Update{UpdateID: seq, PollAnswer: &telegram.PollAnswer{PollID: id, User: telegram.User{ID: 8, FirstName: "Fixture"}, OptionIDs: append([]int{}, options...)}}
	}
	count := func(wantPending, wantRevisions, wantReceipts int) {
		t.Helper()
		var pending, revisions, receipts int
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM early_telegram_vote),(SELECT count(*) FROM prediction_vote_revision),(SELECT count(*) FROM telegram_vote_receipt)`).Scan(&pending, &revisions, &receipts)
		if err != nil || pending != wantPending || revisions != wantRevisions || receipts != wantReceipts {
			t.Fatalf("pending=%d revisions=%d receipts=%d err=%v", pending, revisions, receipts, err)
		}
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if err := inbox(1, before).Handle(canceled, update(10, 0)); err == nil {
		t.Fatal("acknowledged without database")
	}
	count(0, 0, 0)
	webhook := func() int {
		handler := inbox(1, before)
		handler.Log = slog.Default()
		w := telegram.NewWebhookHandler(telegram.Config{WebhookSecret: "fixture"}, handler)
		req := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(`{"update_id":10,"poll_answer":{"poll_id":"inbox-test","user":{"id":8,"first_name":"Fixture"},"option_ids":[0]}}`))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "fixture")
		recorder := httptest.NewRecorder()
		w.ServeHTTP(recorder, req)
		return recorder.Code
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE early_telegram_vote ADD CONSTRAINT reject_inbox_insert CHECK (user_id<>8)"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, "ALTER TABLE early_telegram_vote DROP CONSTRAINT IF EXISTS reject_inbox_insert")
	}()
	if webhook() != http.StatusInternalServerError {
		t.Fatal("failed storage acknowledged")
	}
	count(0, 0, 0)
	if _, err := pool.Exec(ctx, "ALTER TABLE early_telegram_vote DROP CONSTRAINT reject_inbox_insert"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote ADD CONSTRAINT reject_inbox_test CHECK (user_id<>8)"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, "ALTER TABLE prediction_vote DROP CONSTRAINT IF EXISTS reject_inbox_test")
	}()
	if webhook() != http.StatusNoContent {
		t.Fatal("durable handoff not acknowledged")
	}
	count(1, 0, 1)
	if err := inbox(1, deadline).Handle(ctx, update(10, 2)); err != nil {
		t.Fatal(err)
	}
	count(1, 0, 1)
	if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote DROP CONSTRAINT reject_inbox_test"); err != nil {
		t.Fatal(err)
	}
	// Two independent sweepers race with a webhook retry after a restart.
	done := make(chan error, 3)
	for range 2 {
		go func() {
			done <- prediction.NewService(pg.NewPredictionRepository(pool), nil, common.FixedClock(deadline)).RecoverEarlyVotes(ctx)
		}()
	}
	go func() { done <- inbox(1, deadline).Handle(ctx, update(10, 3)) }()
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	count(0, 1, 1)
	votes, err := repo.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 1 || votes[0].OptionIndex != 0 || !votes[0].VotedAt.Equal(before) {
		t.Fatal("original receipt not preserved", err)
	}
	for _, u := range []telegram.Update{update(12, 1), update(11, 2), update(13)} {
		if err := inbox(1, before).Handle(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := inbox(1, deadline).Handle(ctx, update(14, 3)); err != nil {
		t.Fatal(err)
	}
	count(0, 3, 5)
	if votes, err := repo.Votes(ctx, poll.ID); err != nil || len(votes) != 0 {
		t.Fatal("withdrawal overwritten", err)
	}
	other := update(10, 1)
	other.PollAnswer.PollID = "other-bot"
	if err := inbox(2, before).Handle(ctx, other); err != nil {
		t.Fatal(err)
	}
	count(1, 3, 6)
	retention := pg.NewRetentionRepository(pool)
	if _, err := retention.DeleteProcessedUpdatesBefore(ctx, deadline.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	count(1, 3, 2)
	if _, err := retention.DeleteEarlyVotesBefore(ctx, deadline.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := retention.DeleteProcessedUpdatesBefore(ctx, deadline.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	count(0, 3, 0)
}
