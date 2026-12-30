//go:build integration

package postgres_test

import (
	"strconv"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestPlayerLeagueAndWeeklyGoals(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO telegram_user(id,display_name) VALUES(101,'First'),(102,'Later'),(103,'Third')")
	start := time.Date(2026, 6, 1, 1, 0, 0, 0, time.UTC)
	c := pg.NewCompetitionRepository(pool)
	for i := range 7 {
		key := "league-" + strconv.Itoa(i)
		played := start.Add(time.Duration(i) * time.Hour)
		m.ID = common.NewMatchID()
		m.ExternalID = key
		m.ScheduledAt = &played
		m.Status = competition.MatchFinished
		m.Score = &competition.MatchScore{First: 2, Second: 0}
		m.FinishedAt = &played
		if _, err := c.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
		poll := common.NewPollID()
		status := "CLOSED"
		if i == 6 {
			status = "OPEN"
		}
		exec(`INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,telegram_message_id,status,closes_at,first_team_id,second_team_id)
 VALUES($1,-883,$2,$3,11,$4,$5,$6,$7)`, poll.Value, m.ID.Value, key, status, played, m.SecondTeam.ID.Value, m.FirstTeam.ID.Value)
		exec("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES($1,0,0,2),($1,1,2,0),($1,2,1,2),($1,3,2,1)", poll.Value)
		exec("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) VALUES($1,101,0,$2),($1,103,1,$2)", poll.Value, played.Add(-time.Minute))
		if i >= 3 {
			exec("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)VALUES($1,102,0,$2)", poll.Value, played)
		}
		exec("INSERT INTO match_settlement(poll_id,result_hash,settled_at) VALUES($1,'done',$2)", poll.Value, played.Add(time.Hour))
		exec(`WITH line AS (
 INSERT INTO poll_odds_snapshot(poll_id,fixture_id,bookmaker,format_kind,format_size,observed_at)
 VALUES($1,'test','test','BEST_OF',3,$2) RETURNING poll_id)
 INSERT INTO poll_option_odds(poll_id,option_index,price_cents)
 SELECT line.poll_id,o.idx,o.price FROM line CROSS JOIN (VALUES(0,500),(1,300),(2,600),(3,400)) o(idx,price)`, poll.Value, played.Add(time.Duration(i-2)*time.Minute))
	}
	id, user := common.ChatID{Value: -883}, common.UserID{Value: 101}
	repo := pg.NewScoringRepository(pool)
	now := start.AddDate(0, 0, 1)
	report, err := repo.League(ctx, id, user, now, 0)
	if err != nil || report.Polls != 6 || report.Mine.Correct != 6 || report.Mine.Available != 6 || report.Mine.Place != 1 || report.Qualified != 3 {
		t.Fatalf("league scope: %v", err)
	}
	late, err := repo.League(ctx, id, common.UserID{Value: 102}, now, 0)
	if err != nil || late.Mine.Available != 3 || late.Mine.Played != 3 || late.Mine.Place != 2 {
		t.Fatalf("first participation: %v", err)
	}
	w, err := repo.Week(ctx, id, user, now, 0)
	if err != nil || w.Predictions != 6 || w.Correct != 6 || w.Upsets != 2 || w.Streak != 6 || w.Earlier {
		t.Fatalf("weekly challenge: %v", err)
	}
	next := start.AddDate(0, 1, 0)
	archive, err := repo.League(ctx, id, user, next, 1)
	if err != nil || !archive.Complete || archive.Mine.Next <= archive.Mine.Level {
		t.Fatalf("season archive: %v", err)
	}
	exec("UPDATE esport_match SET first_score=0,second_score=2 WHERE external_id='league-0'")
	exec("UPDATE match_poll SET status='CANCELLED' WHERE telegram_poll_id='league-1'")
	w, err = repo.Week(ctx, id, user, now, 0)
	if err != nil || w.Predictions != 5 || w.Correct != 4 || w.Upsets != 0 {
		t.Fatal("correction and cancellation")
	}
	other, err := repo.Week(ctx, common.ChatID{Value: -999}, user, now, 0)
	if err != nil || other.Predictions != 0 {
		t.Fatal("other group")
	}
}
