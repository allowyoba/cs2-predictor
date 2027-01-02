//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type earlyVoteGateway struct {
	prediction.Gateway
	send func() (prediction.SentPoll, error)
}

func (g earlyVoteGateway) Send(context.Context, prediction.Poll) (prediction.SentPoll, error) {
	return g.send()
}

func (g earlyVoteGateway) Close(context.Context, prediction.Poll) error { return nil }

type pendingDeadlineCheck struct{ app.DeadlineCheckStore }

func (pendingDeadlineCheck) PollDeadlineCheckPending(context.Context, time.Time, time.Time) (bool, error) {
	return true, nil
}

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
		for _, answer := range []prediction.TelegramVote{
			{UserID: voter, UpdateID: 10, OptionIDs: []int{0}},
			{UserID: voter, UpdateID: 12, OptionIDs: []int{0}, OptionPersistentIDs: []string{"second"}},
			{UserID: voter, UpdateID: 11, OptionIDs: []int{0}},
			{UserID: withdrew, UpdateID: 13, OptionPersistentIDs: []string{"third"}},
			{UserID: withdrew, UpdateID: 14, OptionIDs: []int{}},
		} {
			clock.now = clock.now.Add(time.Millisecond)
			answer.ReceivedAt, answer.DisplayName = clock.now, "Voter"
			if err := inbound.RecordTelegramVote(ctx, telegramPoll, answer); err != nil {
				return prediction.SentPoll{}, err
			}
		}
		return prediction.SentPoll{PollID: telegramPoll, MessageID: 1,
			OptionPersistentIDs: []string{"first", "second", "third", "fourth"}}, nil
	}}
	service := prediction.NewService(polls, gateway, clock)
	if replayFails {
		if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote ADD CONSTRAINT reject_fixture_vote CHECK (user_id <> 41)"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote DROP CONSTRAINT IF EXISTS reject_fixture_vote"); err != nil {
				t.Error(err)
			}
		})
	}

	poll, err := service.Create(ctx, match, chatID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if poll.TelegramPollID == nil || *poll.TelegramPollID != telegramPoll {
		t.Fatalf("publication did not bind Telegram poll: %+v", poll)
	}
	stored, err := polls.FindByTelegramPollID(ctx, telegramPoll)
	if err != nil || stored == nil || len(stored.Options) != 4 || stored.Options[1].PersistentID != "second" {
		t.Fatalf("single poll missing persisted option mapping: %v", err)
	}
	stored.Options[1].PersistentID = "changed"
	if _, err := polls.SavePoll(ctx, *stored); err != nil {
		t.Fatal(err)
	}
	listed, err := polls.PollsForMatch(ctx, match.ID)
	if err != nil || len(listed) != 1 || len(listed[0].Options) != 4 || listed[0].Options[1].PersistentID != "second" {
		t.Fatalf("batch read lost published option mapping: %v", err)
	}
	if replayFails {
		var pending int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM early_telegram_vote").Scan(&pending); err != nil || pending != 5 {
			t.Fatalf("failed replay left %d pending votes, error %v", pending, err)
		}
		if err := service.ObserveClosed(ctx, *poll.TelegramPollID); err == nil {
			t.Fatal("Telegram closure must wait for buffered votes")
		}
		current, err := polls.FindByTelegramPollID(ctx, *poll.TelegramPollID)
		if err != nil || current == nil || current.Status != prediction.PollOpen {
			t.Fatalf("failed replay left poll in unexpected state: %+v, error %v", current, err)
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

		otherPoll := poll
		otherPoll.ID, otherPoll.ChatID = common.NewPollID(), common.ChatID{Value: -1325}
		otherTelegramPoll := "ready-to-settle"
		otherPoll.TelegramPollID = &otherTelegramPoll
		if _, err := chats.Save(ctx, chat.Settings{ChatID: otherPoll.ChatID, Locale: common.LocaleEN, Active: true, Timezone: "UTC"}); err != nil {
			t.Fatal(err)
		}
		if _, err := polls.SavePoll(ctx, otherPoll); err != nil {
			t.Fatal(err)
		}

		sync := app.CompetitionSynchronization{
			Catalog: catalog, Predictions: service, Settlement: settlement, Subscriptions: subscriptions,
			EventCompletion: app.NewEventCompletionService(catalog, subscriptions, chats, scores, nil, outbox, clock, tx, nil),
			Clock:           clock, Lock: pg.NewClusterLock(pool), Log: slog.Default(),
		}
		if deleted, err := pg.NewRetentionRepository(pool).DeleteEarlyVotesBefore(ctx, clock.now); err != nil || deleted != 0 {
			t.Fatalf("retention deleted %d votes for the open poll, error %v", deleted, err)
		}
		sync.RetryPendingSettlements(ctx)
		if _, settled, err := settlements.Result(ctx, poll.ID); err != nil || settled {
			t.Fatalf("retry with failing replay settled=%v, error=%v", settled, err)
		}
		if _, settled, err := settlements.Result(ctx, otherPoll.ID); err != nil || !settled {
			t.Fatalf("healthy poll settled=%v, error=%v", settled, err)
		}
		if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote DROP CONSTRAINT reject_fixture_vote"); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "UPDATE pending_match_settlement SET retry_at=now()"); err != nil {
			t.Fatal(err)
		}
		sync.DeadlineChecks = pendingDeadlineCheck{}
		sync.RetryPendingSettlements(ctx)
		sync.DeadlineChecks = nil
		acquired, err := sync.Lock.Execute(ctx, "cs2predictor:synchronize-matches", func(ctx context.Context) error {
			sync.RetryPendingSettlements(ctx)
			return nil
		})
		if err != nil || !acquired {
			t.Fatalf("could not hold snapshot lock: acquired=%v, error=%v", acquired, err)
		}
		var retryDue bool
		err = pool.QueryRow(ctx, "SELECT retry_at <= now() FROM pending_match_settlement WHERE match_id=$1", match.ID.Value).Scan(&retryDue)
		if err != nil || !retryDue {
			t.Fatalf("retry was claimed despite deadline priority or lock contention: due=%v, error=%v", retryDue, err)
		}
		// With no subscribed events, the retry must use the persisted score.
		sync.RetryPendingSettlements(ctx)
		originalResult, settled, err := settlements.Result(ctx, poll.ID)
		if err != nil || !settled {
			t.Fatalf("pending match settled=%v, error=%v", settled, err)
		}
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM pending_match_settlement").Scan(&pending); err != nil || pending != 0 {
			t.Fatalf("settlement left %d pending matches, error %v", pending, err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, false); err != nil {
			t.Fatal(err)
		}
		if ids, err := catalog.ClaimPendingSettlements(ctx, 1); err != nil || len(ids) != 0 {
			t.Fatalf("unchanged closed poll was queued: %v, %v", ids, err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
			t.Fatal(err)
		}
		claimed, err := catalog.ClaimPendingSettlements(ctx, 1)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("initial settlement claim: %+v, %v", claimed, err)
		}
		if stored, err := polls.EnqueueTelegramVote(ctx, 1, telegramPoll, prediction.TelegramVote{UserID: voter, OptionIDs: []int{0}, DisplayName: "Voter", UpdateID: 15, ReceivedAt: actualStart.Add(-2 * time.Millisecond)}); err != nil || !stored {
			t.Fatal("lost late receipt", err)
		}
		if err := inbound.RecoverEarlyVotes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := catalog.ClearPendingSettlement(ctx, claimed[0]); err != nil {
			t.Fatal(err)
		}
		sync.RetryPendingSettlements(ctx)
		var delayedPoints int
		err = pool.QueryRow(ctx, "SELECT points FROM score_award WHERE poll_id=$1 AND user_id=$2", poll.ID.Value, voter.Value).Scan(&delayedPoints)
		if err != nil || delayedPoints != 1 {
			var option int
			var dirty, queued, due bool
			diag := pool.QueryRow(ctx, `SELECT v.option_index,s.needs_vote_recount,q.generation IS NOT NULL,COALESCE(q.retry_at<=now(),false)
 FROM match_poll p JOIN prediction_vote v ON v.poll_id=p.id
 JOIN match_settlement s ON s.poll_id=p.id LEFT JOIN pending_match_settlement q ON q.match_id=p.match_id
 WHERE p.id=$1 AND v.user_id=$2`, poll.ID.Value, voter.Value).Scan(&option, &dirty, &queued, &due)
			t.Fatalf("late processing did not correct points: %d, %v (option=%d dirty=%v queued=%v due=%v diagnostic=%v)", delayedPoints, err, option, dirty, queued, due, diag)
		}
		var payload []byte
		err = pool.QueryRow(ctx, `SELECT payload FROM outbox_event WHERE aggregate_id=$1
			AND event_type='telegram.match-result' AND discarded_at IS NULL`, poll.ID.Value.String()).Scan(&payload)
		var notice common.MatchResultNotification
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &notice); err != nil || len(notice.Standings) != 1 || notice.Standings[0].PointsDelta != 1 {
			t.Fatalf("replacement lost the original point baseline: %+v, %v", notice.Standings, err)
		}
		var activeNotices int
		err = pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE aggregate_id=$1
			AND event_type='telegram.match-result' AND discarded_at IS NULL`, poll.ID.Value.String()).Scan(&activeNotices)
		if err != nil || activeNotices != 1 {
			t.Fatalf("corrected match result has %d active notices, error %v", activeNotices, err)
		}
		if err := inbound.RecordTelegramVote(ctx, telegramPoll, prediction.TelegramVote{UserID: voter, OptionIDs: []int{1}, DisplayName: "Voter", UpdateID: 16, ReceivedAt: actualStart}); err != nil {
			t.Fatal(err)
		}
		if result, _, err := settlements.Result(ctx, poll.ID); err != nil || result.NeedsVoteRecount {
			t.Fatalf("vote at kickoff changed settlement: %+v, %v", result, err)
		}
		// A retry keeps its first receipt time even if an older update arrived later.
		received := actualStart.Add(-3 * time.Millisecond)
		for _, answer := range []prediction.TelegramVote{
			{UserID: voter, OptionIDs: []int{1}, UpdateID: 16, ReceivedAt: received},
			{UserID: withdrew, OptionIDs: []int{0}, UpdateID: 17, ReceivedAt: actualStart.Add(-2 * time.Millisecond)},
			{UserID: withdrew, OptionIDs: []int{}, UpdateID: 18, ReceivedAt: received},
		} {
			answer.DisplayName = "Voter"
			if err := inbound.RecordTelegramVote(ctx, telegramPoll, answer); err != nil {
				t.Fatal(err)
			}
		}
		sync.RetryPendingSettlements(ctx)
		votes, err := polls.Votes(ctx, poll.ID)
		if err != nil || len(votes) != 1 || votes[0].UserID != voter || votes[0].OptionIndex != 1 || !votes[0].VotedAt.Equal(received) {
			t.Fatalf("recount replaced a revote or withdrawal: votes=%d err=%v", len(votes), err)
		}
		if result, _, err := settlements.Result(ctx, poll.ID); err != nil || result != originalResult {
			t.Fatalf("recount did not clear the corrected settlement: %+v, %v", result, err)
		}
		if err := pg.MigrateDownTo(ctx, sharedDSN, 110); err != nil {
			t.Fatal(err)
		}
		if err := pg.Migrate(ctx, sharedDSN); err != nil {
			t.Fatal(err)
		}
		if count, err := settlement.Settle(ctx, event, match); err != nil || count != 0 {
			t.Fatalf("migration replayed an unchanged result: count=%d, error=%v", count, err)
		}
		originalMatch := match
		match.Format, _ = competition.NewSeriesFormat(competition.FixedMaps, 3)
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
			t.Fatal(err)
		}
		sync.RetryPendingSettlements(ctx)
		result, settled, err := settlements.Result(ctx, poll.ID)
		if err != nil || !settled || result.Hash != originalResult.Hash || result.ExactPoints != 3 {
			t.Fatalf("format correction did not settle: result=%+v, settled=%v, error=%v", result, settled, err)
		}
		var points, revision int
		err = pool.QueryRow(ctx, `SELECT a.points, s.revision FROM score_award a JOIN match_settlement s USING(poll_id)
			WHERE a.poll_id=$1 AND a.user_id=$2`, poll.ID.Value, voter.Value).Scan(&points, &revision)
		if err != nil || points != 3 || revision != 4 {
			t.Fatalf("format correction points=%d, revision=%d, error=%v", points, revision, err)
		}
		if count, err := settlement.Settle(ctx, event, match); err != nil || count != 0 {
			t.Fatalf("format correction repeated: count=%d, error=%v", count, err)
		}
		match = originalMatch
		corrected, _ := competition.NewMatchScore(1, 2)
		match.Score = &corrected
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
			t.Fatal(err)
		}
		if ready, err := scores.EventSettlementsReady(ctx, chatID, event.ID); err != nil || ready {
			t.Fatalf("tournament recap was ready before result correction: %v, %v", ready, err)
		}
		sync.RetryPendingSettlements(ctx)
		if hash, settled, err := settlements.Result(ctx, poll.ID); err != nil || !settled || hash == originalResult {
			t.Fatalf("closed poll correction did not settle: result=%+v, settled=%v, error=%v", hash, settled, err)
		}
		if ready, err := scores.EventSettlementsReady(ctx, chatID, event.ID); err != nil || !ready {
			t.Fatalf("tournament recap was not ready after result correction: %v, %v", ready, err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM match_settlement WHERE poll_id=$1", poll.ID.Value); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, false); err != nil {
			t.Fatal(err)
		}
		if ids, err := catalog.ClaimPendingSettlements(ctx, 1); err != nil || len(ids) != 1 || ids[0].MatchID != match.ID {
			t.Fatalf("closed poll without settlement was not queued: %v, %v", ids, err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
			t.Fatal(err)
		}
		correction, err := catalog.ClaimPendingSettlements(ctx, 1)
		if err != nil || len(correction) != 1 {
			t.Fatalf("correction did not wake the backed-off match: %v, %v", correction, err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
			t.Fatal(err)
		}
		if err := catalog.ClearPendingSettlement(ctx, correction[0]); err != nil {
			t.Fatal(err)
		}
		newer, err := catalog.ClaimPendingSettlements(ctx, 1)
		if err != nil || len(newer) != 1 || newer[0].Generation <= correction[0].Generation {
			t.Fatalf("stale claim erased the new correction: %v, %v", newer, err)
		}
		if err := catalog.ClearPendingSettlement(ctx, newer[0]); err != nil {
			t.Fatal(err)
		}
		if err := settlements.MarkSettled(ctx, poll.ID, originalResult, clock.now); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "UPDATE match_settlement SET needs_vote_recount=true WHERE poll_id=$1", poll.ID.Value); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, false); err != nil {
			t.Fatal(err)
		}
		reclaimed, err := catalog.ClaimPendingSettlements(ctx, 1)
		if err != nil || len(reclaimed) != 1 || reclaimed[0].MatchID != match.ID {
			t.Fatalf("poll requiring a recount was not queued: %v, %v", reclaimed, err)
		}
		if _, err := pool.Exec(ctx, "UPDATE pending_match_settlement SET retry_at=now() WHERE match_id=$1", match.ID.Value); err != nil {
			t.Fatal(err)
		}
		active, err := catalog.ClaimPendingSettlements(ctx, 1)
		if err != nil || len(active) != 1 {
			t.Fatalf("could not reclaim expired task: %v, %v", active, err)
		}
		if err := catalog.ClearPendingSettlement(ctx, reclaimed[0]); err != nil {
			t.Fatal(err)
		}
		var currentGeneration int64
		if err := pool.QueryRow(ctx, "SELECT generation FROM pending_match_settlement WHERE match_id=$1", match.ID.Value).Scan(&currentGeneration); err != nil || currentGeneration != active[0].Generation {
			t.Fatalf("expired claim removed or changed active generation: %d, %v", currentGeneration, err)
		}
		if err := catalog.ClearPendingSettlement(ctx, active[0]); err != nil {
			t.Fatal(err)
		}
		if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
			t.Fatal(err)
		}
		recreated, err := catalog.ClaimPendingSettlements(ctx, 1)
		if err != nil || len(recreated) != 1 || recreated[0].Generation <= active[0].Generation {
			t.Fatalf("recreated task reused an old generation: %v, %v", recreated, err)
		}
		if err := catalog.ClearPendingSettlement(ctx, reclaimed[0]); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, "SELECT generation FROM pending_match_settlement WHERE match_id=$1", match.ID.Value).Scan(&currentGeneration); err != nil || currentGeneration != recreated[0].Generation {
			t.Fatalf("expired claim removed or changed recreated generation: %d, %v", currentGeneration, err)
		}
	}

	if err := polls.RestoreVotesAtCutoff(ctx, poll.ID, clock.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	votes, err := polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 1 || votes[0].UserID != voter || votes[0].OptionIndex != 1 {
		t.Fatalf("replayed votes = %+v, %v", votes, err)
	}
	if buffered, err := polls.BufferEarlyVote(ctx, telegramPoll, prediction.TelegramVote{}); err != nil || buffered {
		t.Fatalf("published poll was buffered: %v, %v", buffered, err)
	}
	var pending int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM early_telegram_vote").Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending votes = %d, %v", pending, err)
	}
}

func recoveryPageFixture(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	pool, ctx, match := normalizationFixture(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO telegram_chat(id,locale,timezone,title)
		SELECT -10000-n,'EN','UTC','Recovery fixture' FROM generate_series(1,65) n;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,status,closes_at,bot_managed_deadline)
		SELECT lpad(to_hex(n),32,'0')::uuid,-10000-n,$1,'recovery-'||n,'OPEN',now()+interval '1 hour',true
		FROM generate_series(1,65) n
	`, match.ID.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO poll_option(poll_id,option_index,first_score,second_score)
		SELECT id,0,2,0 FROM match_poll;
		INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,display_name,received_at)
		SELECT 'recovery-'||n,n,CASE WHEN n=65 THEN 42 ELSE 41 END,0,'Voter',now()
		FROM generate_series(1,65) n
	`); err != nil {
		t.Fatal(err)
	}

	return pool, ctx
}

func TestEarlyVoteRecoveryContinuesPastFailingPage(t *testing.T) {
	pool, ctx := recoveryPageFixture(t)
	if _, err := pool.Exec(ctx, `ALTER TABLE prediction_vote ADD CONSTRAINT reject_recovery_page CHECK (user_id <> 41)
	`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "ALTER TABLE prediction_vote DROP CONSTRAINT reject_recovery_page"); err != nil {
			t.Error(err)
		}
	})
	service := prediction.NewService(pg.NewPredictionRepository(pool), nil, common.SystemUTCClock())
	if err := service.RecoverEarlyVotes(ctx); err == nil {
		t.Fatal("expected failures from the first page")
	}
	var pending, recovered int
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM early_telegram_vote),
		       (SELECT count(*) FROM prediction_vote WHERE user_id=42)
	`).Scan(&pending, &recovered); err != nil || pending != 64 || recovered != 1 {
		t.Fatalf("pending=%d, recovered=%d, error=%v", pending, recovered, err)
	}
}

func TestEarlyVoteRecoverySkipsLockedPage(t *testing.T) {
	pool, ctx := recoveryPageFixture(t)
	service := prediction.NewService(pg.NewPredictionRepository(pool), nil, common.SystemUTCClock())
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, "SELECT id FROM match_poll ORDER BY id LIMIT 64 FOR UPDATE")
	if err != nil || tag.RowsAffected() != 64 {
		t.Fatal("failed to hold first page", err)
	}
	sweep, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := service.RecoverEarlyVotes(sweep); err != nil {
		t.Fatal("blocked by first page", err)
	}
	check := func(want int) {
		t.Helper()
		var pending, votes, history, independent int
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM early_telegram_vote),count(*),
 (SELECT count(*) FROM prediction_vote_revision),count(*) FILTER(WHERE user_id=42) FROM prediction_vote`).Scan(&pending, &votes, &history, &independent)
		if err != nil || pending != 65-want || votes != want || history != want || independent != 1 {
			t.Fatalf("pending=%d votes=%d revisions=%d independent=%d err=%v", pending, votes, history, independent, err)
		}
	}
	check(1)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := service.RecoverEarlyVotes(ctx); err != nil {
			t.Fatal(err)
		}
		check(65)
	}
}
