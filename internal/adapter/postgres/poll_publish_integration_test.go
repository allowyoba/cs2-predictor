//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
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
	var calls, fail atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot-test/sendPoll" {
			t.Errorf("unexpected Telegram request: %s", r.URL.Path)
		}
		var body struct {
			Description string              `json:"description"`
			Options     []map[string]string `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if !strings.Contains(body.Description, "1–0 · 0–1") || !strings.Contains(body.Description, "H2H: 1–0") {
			t.Error("poll omitted local form or head-to-head")
		}
		calls.Add(1)
		switch fail.Load() {
		case 400:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"rejected"}`)
			return
		case 502:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":502,"description":"topic"}`)
			return
		case 1:
			panic(http.ErrAbortHandler)
		case 3:
			for i, option := range body.Options {
				option["persistent_id"] = "opt" + strconv.Itoa(i)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 125, "poll": map[string]any{"id": "rollback", "options": body.Options}}})
			return
		case 2:
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":124,"poll":{"id":"recovered"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":123,"poll":{"id":"managed"}}}`)
	}))
	defer server.Close()
	client := telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client())
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	gateway := telegram.NewPollGateway(client, catalog, chats, texts, slog.Default(), telegram.PollEnrichmentSources{Rankings: pg.NewEnrichmentRepository(pool)})
	gateway.Attempts = polls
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

	for _, tc := range []struct {
		name    string
		failure int32
		retry   bool
	}{
		{"disconnect", 1, false}, {"upstream", 502, false}, {"rejection", 400, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := match
			m.ID, m.ExternalID = common.NewMatchID(), tc.name
			m, err := catalog.SaveMatch(ctx, m)
			if err != nil {
				t.Fatal(err)
			}
			fail.Store(tc.failure)
			before := calls.Load()
			if _, created, err := service.Ensure(ctx, m, chatID, nil); err == nil || created || calls.Load() != before+1 {
				t.Fatal("failed attempt not recorded")
			}
			fail.Store(2)
			next := pg.NewPredictionRepository(pool)
			gateway.Attempts = next
			replacement := prediction.NewService(next, gateway, common.FixedClock(now))
			_, created, err := replacement.Ensure(ctx, m, chatID, nil)
			if tc.retry {
				if err != nil || !created || calls.Load() != before+2 {
					t.Fatal("refusal prevented recovery", err)
				}
			} else if !errors.Is(err, prediction.ErrPollUnconfirmed) || created || calls.Load() != before+1 {
				t.Fatal("unsafe retry after restart")
			}
		})
	}
	t.Run("rollback after Telegram accepted the poll", func(t *testing.T) {
		m := match
		m.ID, m.ExternalID = common.NewMatchID(), "rollback"
		m, err := catalog.SaveMatch(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "ALTER TABLE match_poll ADD CONSTRAINT simulate_lost_binding CHECK (telegram_poll_id IS NULL) NOT VALID"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_, _ = pool.Exec(ctx, "ALTER TABLE match_poll DROP CONSTRAINT IF EXISTS simulate_lost_binding")
		}()
		odds := pg.NewOddsRepository(pool)
		odds.Bookmaker = "internal:receipt"
		service.Odds = receiptOdds{store: odds}
		fail.Store(3)
		before := calls.Load()
		if _, created, err := service.Ensure(ctx, m, chatID, nil); err == nil || created || calls.Load() != before+1 {
			t.Fatal("failed to simulate lost binding")
		}
		if _, err := pool.Exec(ctx, "ALTER TABLE match_poll DROP CONSTRAINT simulate_lost_binding"); err != nil {
			t.Fatal(err)
		}
		next := pg.NewPredictionRepository(pool)
		gateway.Attempts = next
		replacement := prediction.NewService(next, gateway, common.FixedClock(now))
		if _, created, err := replacement.Ensure(ctx, m, chatID, nil); err == nil || created || calls.Load() != before+1 {
			t.Fatal("duplicate after lost binding")
		}
	})
	var held common.PollID
	var token string
	if err := pool.QueryRow(ctx, `SELECT poll_id, token::text FROM match_poll_attempt
 WHERE telegram_poll_id='rollback' AND telegram_message_id=125 AND acknowledged_at >= attempted_at`).Scan(&held.Value, &token); err != nil {
		t.Fatal("missing independent receipt", err)
	}
	if polls.FinishMatchPoll(ctx, held, token, false) == nil || polls.RecordMatchPollReceipt(ctx, held, token, "other", 126, nil) == nil {
		t.Fatal("accepted delivery could be released or overwritten")
	}
	var unresolved int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM match_poll_attempt").Scan(&unresolved); err != nil || unresolved != 3 {
		t.Fatal("incorrect unresolved count", unresolved, err)
	}

	assertPollDeliveryState(t, ctx, pool, "match_poll_unconfirmed", 0)
	if _, err := pool.Exec(ctx, "UPDATE match_poll_attempt SET attempted_at=now()-interval '3 minutes'"); err != nil {
		t.Fatal(err)
	}
	assertPollDeliveryState(t, ctx, pool, "match_poll_unconfirmed", 3)
	before := calls.Load()
	if err := service.RecordTelegramVote(ctx, "rollback", prediction.TelegramVote{
		UserID: common.UserID{Value: 120}, UpdateID: 41, OptionPersistentIDs: []string{"opt1"}, DisplayName: "Voter", ReceivedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, "SELECT acknowledged_at FROM match_poll_attempt WHERE poll_id=$1 AND publication IS NOT NULL", held.Value).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET closes_at=closes_at+interval '1 minute' WHERE id=$1", held.Value); err != nil {
		t.Fatal(err)
	}
	if count, err := service.RecoverPublications(ctx); err != nil || count != 0 {
		t.Fatal("changed deadline recovered", count, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET closes_at=closes_at-interval '1 minute' WHERE id=$1", held.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET first_team_id=second_team_id,second_team_id=first_team_id WHERE id=$1", held.Value); err != nil {
		t.Fatal(err)
	}
	if count, err := service.RecoverPublications(ctx); err != nil || count != 0 {
		t.Fatal("changed teams recovered", count, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET first_team_id=second_team_id,second_team_id=first_team_id WHERE id=$1", held.Value); err != nil {
		t.Fatal(err)
	}
	if err := service.RecordTelegramVote(ctx, "unrelated", prediction.TelegramVote{
		UserID: common.UserID{Value: 120}, UpdateID: 42, OptionIDs: []int{1}, DisplayName: "Voter", ReceivedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if deleted, err := pg.NewRetentionRepository(pool).DeleteEarlyVotesBefore(ctx, time.Now().Add(time.Minute)); err != nil || deleted != 1 {
		t.Fatal("retention", deleted, err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote ADD CONSTRAINT reject_recovered_vote CHECK (user_id <> 120)"); err != nil {
		t.Fatal(err)
	}
	for _, lock := range []string{
		"SELECT FROM match_poll WHERE id=$1 FOR UPDATE",
		"SELECT FROM match_poll_attempt WHERE poll_id=$1 FOR UPDATE",
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, lock, held.Value); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		count, err := service.RecoverPublications(short)
		cancel()
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if err != nil || count != 0 || calls.Load() != before {
			t.Fatal("busy publication must be skipped without redelivery", lock, count, err)
		}
	}
	results := make(chan int, 2)
	for range 2 {
		go func() {
			svc := prediction.NewService(pg.NewPredictionRepository(pool), gateway, common.FixedClock(now))
			count, err := svc.RecoverPublications(ctx)
			if err != nil {
				t.Error(err)
			}
			results <- count
		}()
	}
	if count := <-results + <-results; count != 1 || calls.Load() != before {
		t.Fatal("recovery count", count)
	}
	var published time.Time
	if err := pool.QueryRow(ctx, "SELECT published_at FROM match_poll WHERE id=$1 AND telegram_poll_id='rollback' AND telegram_message_id=125", held.Value).Scan(&published); err != nil || !published.Equal(at) {
		t.Fatal("publication time", err)
	}
	bound, err := polls.FindPoll(ctx, held)
	if err != nil || bound == nil || !bound.Odds.Matches(format) {
		t.Fatal("instant snapshot missing", err)
	}
	for i, opt := range bound.Options {
		if bound.Odds.Prices[opt.Score.String()] != 301+i {
			t.Fatal("changed price")
		}
	}
	var queued int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM early_telegram_vote WHERE telegram_poll_id='rollback'").Scan(&queued); err != nil || queued != 1 {
		t.Fatal("lost deferred vote", queued, err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote DROP CONSTRAINT reject_recovered_vote"); err != nil {
		t.Fatal(err)
	}
	restarted := prediction.NewService(pg.NewPredictionRepository(pool), gateway, common.FixedClock(now))
	for range 2 {
		if err := restarted.RecoverEarlyVotes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM early_telegram_vote").Scan(&queued); err != nil || queued != 0 || calls.Load() != before {
		t.Fatal("replay did not drain safely", queued, err)
	}
	votes, err := polls.Votes(ctx, held)
	if err != nil || len(votes) != 1 || votes[0].OptionIndex != 1 {
		t.Fatal("early vote missing", len(votes), err)
	}
	assertPollDeliveryState(t, ctx, pool, "match_poll_unconfirmed", 2)

}

type receiptOdds struct {
	prediction.OddsPreparer
	store *pg.OddsRepository
}

func (receiptOdds) PreparePolicy(context.Context, competition.Match, common.ChatID) (prediction.OddsPlan, error) {
	return prediction.OddsPlan{Mode: prediction.OddsInstant}, nil
}
func (o receiptOdds) PrepareInstant(ctx context.Context, p prediction.Poll) (*prediction.OddsSnapshot, error) {
	now := time.Now().UTC()
	p.Odds = &prediction.OddsSnapshot{Bookmaker: o.store.Bookmaker, FixtureID: p.MatchID.Value.String(), ObservedAt: now, TrainedBefore: &now, FormatKind: competition.BestOf, FormatSize: 3, Prices: map[string]int{}, Probabilities: map[string]float64{}}
	for i, opt := range p.Options {
		p.Odds.Prices[opt.Score.String()] = 301 + i
		p.Odds.Probabilities[opt.Score.String()] = 0.25
	}
	return p.Odds, o.store.FreezeInstant(ctx, p)
}
