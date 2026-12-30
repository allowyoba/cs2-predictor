//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestAIQualityOneMatchTwoScoringRules(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	polls := pg.NewPredictionRepository(pool)
	chats := pg.NewChatRepository(pool)
	stats := pg.NewScoringRepository(pool)
	ai := pg.NewAIPredictionRepository(pool)
	player := common.UserID{Value: 80}
	a, b := common.ChatID{Value: -883}, common.ChatID{Value: -884}
	start := m.ScheduledAt.Truncate(time.Second).Add(-time.Hour)
	at := start.Add(-time.Hour)
	confidence := 40
	in := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: at, Match: m, Allowed: m.Format.PossibleScores(), Context: []byte(`{}`)}
	if err := ai.Save(ctx, in, aipredictor.Answer{First: 2, Reason: "fixture", Confidence: &confidence, Facts: []string{}, Missing: []string{}}, at); err != nil {
		t.Fatal(err)
	}
	var entries []prediction.Poll
	for i, group := range []common.ChatID{a, b} {
		mode := competition.PointsCurrent
		if i == 1 {
			mode = competition.PointsSeries
		}
		if _, err := chats.Save(ctx, chat.Settings{ChatID: group, Locale: common.LocaleRU, Timezone: "UTC", Title: "Test", Active: true, PointsMode: mode}); err != nil {
			t.Fatal(err)
		}
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, group.Value, string(common.ChatAIParticipant), true); err != nil {
			t.Fatal(err)
		}
		msg := int64(42)
		p := prediction.Poll{ID: common.NewPollID(), ChatID: group, MatchID: m.ID, FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, ClosesAt: start, Status: prediction.PollOpen, TelegramMessageID: &msg}
		for n, s := range m.Format.PossibleScores() {
			p.Options = append(p.Options, prediction.Option{Index: n, Score: s})
		}
		if _, err := polls.SavePoll(ctx, p); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, p)
		if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: player, DisplayName: "player", OptionIndex: 0, VotedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := ai.Enroll(ctx, at); err != nil {
		t.Fatal(err)
	}
	// The deadline passed, but Telegram has not confirmed closure.
	ids := []common.PollID{entries[0].ID, entries[1].ID}
	if found, err := stats.AIForecasts(ctx, ids); err != nil || len(found) != 0 {
		t.Fatal("deadline alone revealed open forecasts")
	}
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2}
	m.ActualStartedAt = &start
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	settle := scoring.NewService(polls, stats, common.FixedClock(start.Add(time.Hour)))
	for _, p := range entries {
		p.Status = prediction.PollClosed
		stored, err := polls.SavePoll(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := settle.Settle(ctx, competition.Event{ID: m.EventID, Game: competition.GameCS2}, m, stored); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := stats.AIForecasts(ctx, ids); err != nil || len(found) != 2 {
		t.Fatal("missing forecasts after closure")
	}
	check := func(group *common.ChatID, count, points int) {
		t.Helper()
		report, err := stats.AIQuality(ctx, player, scoring.AllTime().ForChat(group))
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Groups) != 1 || len(report.Confidence) != 1 || report.Confidence[0].Count != 1 || len(report.Horizons) != 1 || report.Horizons[0].Count != 1 {
			t.Fatal("duplicated forecast")
		}
		g := report.Groups[0]
		if g.Predictions != 1 || g.Correct != 1 || g.Exact != 1 || g.ScoredPolls != count || g.Points != points {
			t.Fatalf("expected %d points from %d polls, got %d from %d", points, count, g.Points, g.ScoredPolls)
		}
	}
	check(nil, 2, 5)
	check(&a, 1, 2)
	check(&b, 1, 3)
	if _, err := pool.Exec(ctx, `UPDATE prediction_vote SET voted_at=$1 WHERE poll_id=$2`, start, entries[1].ID.Value); err != nil {
		t.Fatal(err)
	}
	check(nil, 1, 2)
	if _, err := pool.Exec(ctx, `UPDATE ai_poll_entry SET enrolled_at=$1 WHERE poll_id=$2`, start, entries[0].ID.Value); err != nil {
		t.Fatal(err)
	}
	quality, err := stats.AIQuality(ctx, player, scoring.AllTime())
	if err != nil || len(quality.Groups) > 0 {
		t.Fatal("late enrolment or vote counted")
	}
	forecast, err := stats.AIForecast(ctx, entries[0].ID)
	if err != nil || forecast != nil {
		t.Fatal("late forecast exposed")
	}
}
