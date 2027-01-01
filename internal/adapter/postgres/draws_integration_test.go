//go:build integration

package postgres_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestDrawsCountInPersonalHistoryWithoutBackingEitherTeam(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewScoringRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	user, group := common.UserID{Value: 101}, common.ChatID{Value: -883}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO telegram_user(id,display_name) VALUES(101,'First')")
	now := time.Now().UTC()
	m.Status = competition.MatchFinished
	m.Format = competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}
	for i, scores := range [][2]int{{2, 2}, {1, 1}, {2, 1}, {1, 2}, {1, 1}, {2, 2}, {1, 1}, {1, 1}} {
		played := now.Add(time.Hour * time.Duration(i-10))
		key := "draw-" + strconv.Itoa(i)
		m.ID = common.NewMatchID()
		m.ExternalID = key
		m.ScheduledAt, m.FinishedAt = &played, &played
		m.Score = &competition.MatchScore{First: scores[1], Second: 2 - scores[1]}
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
		id := common.NewPollID()
		exec(`INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,telegram_message_id,status,closes_at,first_team_id,second_team_id)
   VALUES($1,-883,$2,$3,11,'CLOSED',$4,$5,$6)`, id.Value, m.ID.Value, key, played, m.SecondTeam.ID.Value, m.FirstTeam.ID.Value)
		exec("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES($1,0,$2,$3)", id.Value, 2-scores[0], scores[0])
		exec("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) VALUES($1,101,0,$2)", id.Value, played.Add(-time.Minute))
		exec("INSERT INTO match_settlement(poll_id,result_hash,settled_at)VALUES($1,'done',$2)", id.Value, played)
		if i == 7 {
			exec("UPDATE match_poll SET status='CANCELLED' WHERE id=$1", id.Value)
		}
	}
	const game = competition.GameCS2
	predictions, err := repo.ScopedUserPredictions(ctx, user, game, &group, 20)
	if err != nil || len(predictions) != 7 {
		t.Fatalf("predictions %d: %v", len(predictions), err)
	}
	if p := predictions[0]; !p.Correct || p.TeamID != (common.TeamID{}) || p.TeamName != "" {
		t.Fatal("draw credited to a team")
	}
	if p := predictions[1]; !p.Correct || p.TeamID != m.FirstTeam.ID {
		t.Fatal("reversed match lost")
	}
	insights := scoring.BuildPersonalInsights(predictions, now)
	if insights.CurrentStreak != 3 || insights.LongestStreak != 3 || insights.Recent.Correct != 5 {
		t.Fatal("wrong personal form")
	}
	streak, err := repo.PersonalBestStreak(ctx, user, game, &group)
	if err != nil || streak != 3 {
		t.Fatalf("all-time streak %d: %v", streak, err)
	}
	progress, err := repo.PlayerProgress(ctx, &group, user, game, now)
	if err != nil || progress.Records.LongestRun != streak || progress.Records.Predictions != 7 {
		t.Fatalf("calendar and personal form disagree: %v", err)
	}
	bias, err := repo.ScopedUserTeamBias(ctx, user, game, &group, 5)
	if err != nil || len(bias) != 2 {
		t.Fatalf("bias: %v", err)
	}
	for _, b := range bias {
		if b.Matches != 7 || b.Correct != 5 || b.Wins != b.Picks || b.TeamID == m.FirstTeam.ID && b.Picks != 3 || b.TeamID == m.SecondTeam.ID && b.Picks != 0 {
			t.Fatal("draw assigned to a side")
		}
	}
	facts, err := repo.ScopedUserPredictionFacts(ctx, user, game, &group, 10)
	if err != nil || len(facts) != 7 || !facts[0].Correct || !facts[0].PredictedDraw || facts[3].Correct || !facts[3].PredictedDraw || facts[4].Correct || facts[4].PredictedDraw {
		t.Fatalf("draw classifications: %v", err)
	}
	if facts[3].Ranked() || slices.Contains(scoring.TagMistake(facts[3], 1), scoring.MistakeUnfamiliar) {
		t.Fatal("inferred a favourite or unfamiliar team on a draw pick")
	}
	if bets, err := repo.ScopedUserBets(ctx, user, &group, game, "correct", 10); err != nil || len(bets) != 5 {
		t.Fatalf("history: %v", err)
	}

	checkEfficiency := func(points, possible, count int) {
		t.Helper()
		picks, err := repo.ScopedUserPredictions(ctx, user, game, &group, 20)
		if err != nil {
			t.Fatal(err)
		}
		e := scoring.BuildPersonalInsights(picks, now).Efficiency
		if e == nil || e.Points != points || e.Possible != possible || e.Predictions != count {
			t.Fatalf("efficiency %+v", e)
		}
	}
	checkEfficiency(0, 14, 7)
	exec("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,101,2,'EXACT_SCORE',now())", predictions[0].PollID.Value)
	checkEfficiency(2, 14, 7)
	exec("UPDATE match_settlement SET needs_vote_recount=true WHERE poll_id=$1", predictions[0].PollID.Value)
	checkEfficiency(0, 12, 6)
	exec("DELETE FROM match_settlement WHERE poll_id=$1", predictions[1].PollID.Value)
	checkEfficiency(0, 10, 5)
}
