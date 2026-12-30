//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestChatRulesArchiveTiebreakForCompletedTournament(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	scores := pg.NewScoringRepository(pool)
	id := common.ChatID{Value: -883}
	settings, err := chats.Find(ctx, id)
	if err != nil || settings == nil || settings.QuietSilent || settings.ExactTiebreak || settings.EventTableMode != chat.EventTableDefault || settings.NotificationMode != chat.NotifyStandard {
		t.Fatal("expected legacy defaults")
	}
	now := time.Now().UTC()
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2}
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: id, MatchID: m.ID, Status: prediction.PollClosed, ClosesAt: now}
	for i, s := range m.Format.PossibleScores() {
		poll.Options = append(poll.Options, prediction.Option{Index: i, Score: s})
	}
	if _, err := polls.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	var awards []scoring.Award
	for i, kind := range []scoring.AwardKind{scoring.AwardExactScore, scoring.AwardOutcome} {
		user := common.UserID{Value: int64(1 + i)}
		option := optionIndexFor(poll.Options, competition.MatchScore{First: 2, Second: i})
		if err := polls.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: user, OptionIndex: option, DisplayName: "Player", VotedAt: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		awards = append(awards, scoring.Award{PollID: poll.ID, UserID: user, Points: 2, Kind: kind, AwardedAt: now})
	}
	if err := scores.ReplaceAwards(ctx, poll.ID, awards); err != nil {
		t.Fatal(err)
	}
	if err := pg.NewSettlementRepository(pool).MarkSettled(ctx, poll.ID, scoring.SettlementResult{Hash: "score", ExactPoints: 2}, now); err != nil {
		t.Fatal(err)
	}
	check := func(period scoring.StatsPeriod, second int) {
		t.Helper()
		for _, read := range []func() ([]scoring.UserStanding, error){
			func() ([]scoring.UserStanding, error) { return scores.Leaderboard(ctx, id, period) },
			func() ([]scoring.UserStanding, error) { return scores.SettlementRanks(ctx, id, period) },
		} {
			rows, err := read()
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || rows[0].Rank != 1 || rows[1].Rank != second {
				t.Fatalf("wrong rank for period %s, expected second rank %d", period.Kind, second)
			}
		}
	}
	event := scoring.ForEvent(m.EventID)
	check(event, 1)
	settings.ExactTiebreak = true
	settings.QuietSilent = true
	settings.EventTableMode = chat.EventTableTopFive
	settings.NotificationMode = chat.NotifyCompact
	if _, err := chats.Save(ctx, *settings); err != nil {
		t.Fatal(err)
	}
	loaded, err := chats.Find(ctx, id)
	if err != nil || loaded == nil || !loaded.QuietSilent || !loaded.ExactTiebreak || loaded.EventTableMode != chat.EventTableTopFive || loaded.NotificationMode != chat.NotifyCompact {
		t.Fatal("settings not persisted")
	}
	check(event, 2)
	if err := scores.MarkEventCompleted(ctx, id, m.EventID, scoring.EventCompletion{ResultHash: "first"}, now); err != nil {
		t.Fatal(err)
	}
	settings.ExactTiebreak = false
	if _, err := chats.Save(ctx, *settings); err != nil {
		t.Fatal(err)
	}
	if err := scores.MarkEventCompleted(ctx, id, m.EventID, scoring.EventCompletion{ResultHash: "corrected"}, now); err != nil {
		t.Fatal(err)
	}
	check(event, 2)
	both := event
	both.TeamIDs = []common.TeamID{m.FirstTeam.ID, m.SecondTeam.ID}
	rows, err := scores.Leaderboard(ctx, id, both)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Predictions != 1 || rows[0].Points != 2 || rows[1].Rank != 2 {
		t.Fatal("a match with two followed teams must contribute only once")
	}
	both.TeamIDs = []common.TeamID{}
	rows, err = scores.Leaderboard(ctx, id, both)
	if err != nil || len(rows) != 0 {
		t.Fatal("empty team set must not reveal tournament standings")
	}
	check(scoring.AllTime(), 1)
}
