//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/app"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type earlyVoteGateway struct {
	prediction.Gateway
	send func() (prediction.SentPoll, error)
}

func (g earlyVoteGateway) Send(context.Context, prediction.Poll) (prediction.SentPoll, error) {
	return g.send()
}

func (g earlyVoteGateway) Close(context.Context, prediction.Poll) error { return nil }

func TestEarlyTelegramVotesReplayWhenPollIsPublished(t *testing.T) {
	t.Run("during publication", func(t *testing.T) { testEarlyTelegramVoteReplay(t, false) })
	t.Run("after transient replay failure", func(t *testing.T) { testEarlyTelegramVoteReplay(t, true) })
}

func testEarlyTelegramVoteReplay(t *testing.T, replayFails bool) {
	t.Helper()
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	chats := pg.NewChatRepository(pool)
	clock := &oddsTestClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	chatID := common.ChatID{Value: -1324}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleEN, Active: true, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: "early-votes", Provider: "PANDASCORE", Game: competition.GameCS2,
		Name: "Early Votes", Status: competition.EventUpcoming,
	})
	if err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	start := clock.now.Add(time.Hour)
	match, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "early-vote-match",
		Format: format, Status: competition.MatchNotStarted, ScheduledAt: &start,
		FirstTeam:  &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "early-a"},
		SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "early-b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	const telegramPoll = "unbound-poll"
	voter := common.UserID{Value: 41}
	withdrew := common.UserID{Value: 42}
	inbound := prediction.NewService(polls, nil, clock)
	gateway := earlyVoteGateway{send: func() (prediction.SentPoll, error) {
		for _, answer := range []struct {
			user    common.UserID
			update  int64
			options []int
		}{
			{voter, 10, []int{0}},
			{voter, 12, []int{1}},
			{voter, 11, []int{0}},
			{withdrew, 13, []int{0}},
			{withdrew, 14, nil},
		} {
			clock.now = clock.now.Add(time.Millisecond)
			if err := inbound.RecordTelegramVote(ctx, telegramPoll, answer.user, answer.options, nil, "Voter", answer.update); err != nil {
				return prediction.SentPoll{}, err
			}
		}
		return prediction.SentPoll{PollID: telegramPoll, MessageID: 1}, nil
	}}
	service := prediction.NewService(polls, gateway, clock)
	if replayFails {
		if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote ADD CONSTRAINT reject_fixture_vote CHECK (user_id <> 41)"); err != nil {
			t.Fatal(err)
		}
	}

	poll, err := service.Create(ctx, match, chatID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if poll.TelegramPollID == nil || *poll.TelegramPollID != telegramPoll {
		t.Fatalf("publication did not bind Telegram poll: %+v", poll)
	}
	if replayFails {
		var pending int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM early_telegram_vote").Scan(&pending); err != nil || pending != 5 {
			t.Fatalf("failed replay left %d pending votes, error %v", pending, err)
		}
		actualStart := clock.now.Add(time.Second)
		score, _ := competition.NewMatchScore(2, 1)
		match.Status, match.ActualStartedAt, match.Score = competition.MatchFinished, &actualStart, &score
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, false); err != nil {
			t.Fatal(err)
		}
		clock.now = actualStart.Add(time.Second)
		tx := func(ctx context.Context, work func(context.Context) error) error {
			return pg.RunInTx(ctx, pool, work)
		}
		settlements, scores := pg.NewSettlementRepository(pool), pg.NewScoringRepository(pool)
		outbox, subscriptions := pg.NewOutbox(pool), pg.NewSubscriptionRepository(pool)
		settlement := app.NewResultSettlementService(polls, scores, settlements, scoring.NewService(polls, scores, clock), outbox, clock, tx)
		if count, err := settlement.Settle(ctx, event, match); count != 0 || !errors.Is(err, prediction.ErrEarlyVoteReplay) {
			t.Fatalf("settled with pending votes: count=%d, error=%v", count, err)
		}

		sync := app.CompetitionSynchronization{
			Catalog: catalog, Predictions: service, Settlement: settlement, Subscriptions: subscriptions,
			EventCompletion: app.NewEventCompletionService(catalog, subscriptions, chats, scores, nil, outbox, clock, tx, nil),
			Clock:           clock, Lock: pg.NewClusterLock(pool), Log: slog.Default(),
		}
		if deleted, err := pg.NewRetentionRepository(pool).DeleteEarlyVotesBefore(ctx, clock.now); err != nil || deleted != 0 {
			t.Fatalf("retention deleted %d votes for the open poll, error %v", deleted, err)
		}
		sync.SynchronizeMatches(ctx)
		if _, settled, err := settlements.ResultHash(ctx, poll.ID); err != nil || settled {
			t.Fatalf("retry with failing replay settled=%v, error=%v", settled, err)
		}
		if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote DROP CONSTRAINT reject_fixture_vote"); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "UPDATE pending_match_settlement SET retry_at=now()"); err != nil {
			t.Fatal(err)
		}
		// With no subscribed events, the retry must use the persisted score.
		sync.SynchronizeMatches(ctx)
		originalHash, settled, err := settlements.ResultHash(ctx, poll.ID)
		if err != nil || !settled {
			t.Fatalf("pending match settled=%v, error=%v", settled, err)
		}
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM pending_match_settlement").Scan(&pending); err != nil || pending != 0 {
			t.Fatalf("settlement left %d pending matches, error %v", pending, err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, false); err != nil {
			t.Fatal(err)
		}
		if ids, err := catalog.ClaimPendingSettlements(ctx); err != nil || len(ids) != 0 {
			t.Fatalf("unchanged closed poll was queued: %v, %v", ids, err)
		}
		corrected, _ := competition.NewMatchScore(1, 2)
		match.Score = &corrected
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
			t.Fatal(err)
		}
		sync.SynchronizeMatches(ctx)
		if hash, settled, err := settlements.ResultHash(ctx, poll.ID); err != nil || !settled || hash == originalHash {
			t.Fatalf("closed poll correction did not settle: hash=%s, settled=%v, error=%v", hash, settled, err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM match_settlement WHERE poll_id=$1", poll.ID.Value); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, false); err != nil {
			t.Fatal(err)
		}
		if ids, err := catalog.ClaimPendingSettlements(ctx); err != nil || len(ids) != 1 || ids[0] != match.ID {
			t.Fatalf("closed poll without settlement was not queued: %v, %v", ids, err)
		}
	}

	if err := polls.RestoreVotesAtCutoff(ctx, poll.ID, clock.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	votes, err := polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 1 || votes[0].UserID != voter || votes[0].OptionIndex != 1 {
		t.Fatalf("replayed votes = %+v, %v", votes, err)
	}
	if buffered, err := polls.BufferEarlyVote(ctx, telegramPoll, prediction.EarlyTelegramVote{}); err != nil || buffered {
		t.Fatalf("published poll was buffered: %v, %v", buffered, err)
	}
	var pending int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM early_telegram_vote").Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending votes = %d, %v", pending, err)
	}
}
