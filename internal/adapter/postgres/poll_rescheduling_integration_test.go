//go:build integration

package postgres_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

func TestPandaScoreBudgetIsSharedAndRolling(t *testing.T) {
	pool, ctx := newTestPool(t)
	first := pg.NewPandaScoreBudget(pool)
	second := pg.NewPandaScoreBudget(pool)
	const token = "shared-token-hash"
	_, err := pool.Exec(ctx, `INSERT INTO pandascore_request
		SELECT $1, clock_timestamp(), false FROM generate_series(1,799)
		UNION ALL SELECT $1, clock_timestamp(), true FROM generate_series(1,99)
		UNION ALL SELECT $1, clock_timestamp()-interval '61 minutes', false`, token)
	if err != nil {
		t.Fatal(err)
	}
	var regular, deadline atomic.Int32
	var workers sync.WaitGroup
	for i := range 12 {
		workers.Go(func() {
			budget := first
			if i%4 >= 2 {
				budget = second
			}
			isDeadline := i%2 == 0
			ok, err := budget.Reserve(ctx, token, isDeadline)
			if err != nil {
				t.Error(err)
			}
			if !ok {
				return
			}
			if isDeadline {
				deadline.Add(1)
			} else {
				regular.Add(1)
			}
		})
	}
	workers.Wait()
	if regular.Load() != 1 || deadline.Load() != 1 {
		t.Fatalf("accepted regular=%d deadline=%d", regular.Load(), deadline.Load())
	}
	if err := first.Cooldown(ctx, "another-token", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	ok, err := second.Reserve(ctx, "another-token", true)
	if err != nil || ok {
		t.Fatalf("ignored cooldown from another replica: %v %v", ok, err)
	}
}

func TestPollDeadlineClaimsAndVoteRecovery(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	chats := pg.NewChatRepository(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	deadline := now.Add(15 * time.Second)
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: "deadline-event", Name: "Cup",
		Game: competition.GameCS2, Provider: "PANDASCORE", Status: competition.EventRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "74815",
		ScheduledAt: &deadline, Status: competition.MatchNotStarted, Format: format,
	})
	if err != nil {
		t.Fatal(err)
	}
	var poll prediction.Poll
	for i := range 2 {
		chatID := common.ChatID{Value: int64(-270 - i)}
		_, err = chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleEN, Timezone: "UTC", Active: true})
		if err != nil {
			t.Fatal(err)
		}
		pollID := fmt.Sprintf("deadline-%d", i)
		messageID := int64(i + 1)
		poll, err = polls.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, ClosesAt: deadline, Status: prediction.PollOpen,
			TelegramPollID: &pollID, TelegramMessageID: &messageID, BotManagedDeadline: true,
			Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2}}, {Index: 1, Score: competition.MatchScore{First: 2, Second: 1}}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := catalog.NotePollScheduleObserved(ctx, match.ID, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	pending, err := catalog.PollDeadlineCheckPending(ctx, now, now.Add(20*time.Second))
	if err != nil || pending {
		t.Fatalf("fresh bulk snapshot should defer a point check: %v, %v", pending, err)
	}
	now = now.Add(5 * time.Second)
	checks, err := catalog.ClaimPollDeadlineChecks(ctx, now, now.Add(20*time.Second), 4)
	if err != nil || len(checks) != 1 || checks[0].MatchID != match.ID || !checks[0].Deadline.Equal(deadline) {
		t.Fatalf("deadline checks = %+v, %v", checks, err)
	}
	checks, err = catalog.ClaimPollDeadlineChecks(ctx, now, now.Add(20*time.Second), 4)
	if err != nil || len(checks) != 0 {
		t.Fatalf("already claimed deadline: %+v, %v", checks, err)
	}

	voter := common.UserID{Value: 290}
	lateVoter := common.UserID{Value: 291}
	for _, vote := range []struct {
		user    common.UserID
		at      time.Time
		options []int
	}{
		{voter, now, []int{0}},
		{voter, now.Add(4 * time.Second), []int{1}},
		{voter, now.Add(5 * time.Second), nil},
		{lateVoter, now.Add(6 * time.Second), []int{1}},
	} {
		service := prediction.NewService(polls, nil, common.FixedClock(vote.at))
		if err := service.RecordVote(ctx, *poll.TelegramPollID, vote.user, vote.options, nil, "Voter"); err != nil {
			t.Fatal(err)
		}
	}
	if err := polls.RestoreVotesAtCutoff(ctx, poll.ID, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	votes, err := polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 1 || votes[0].UserID != voter || votes[0].OptionIndex != 0 {
		t.Fatalf("votes at actual start: %+v, %v", votes, err)
	}
}
