//go:build integration

package postgres_test

import (
	"strconv"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestProgressIncludesOpeningBalanceAndLocalDays(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE telegram_chat SET timezone='Europe/Berlin',exact_tiebreak=true WHERE id=-883")
	exec("INSERT INTO telegram_user(id,display_name) VALUES(101,'First'),(102,'Later')")
	now := time.Date(2026, 3, 29, 22, 50, 0, 0, time.UTC)
	c := pg.NewCompetitionRepository(pool)
	for i, played := range []time.Time{now.AddDate(0, 0, -80), now.Add(-26 * time.Hour), now.Add(-23 * time.Hour), now.Add(-time.Hour), now.Add(-30 * time.Minute), now.Add(-10 * time.Minute)} {
		key := "progress-" + strconv.Itoa(i)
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
		exec(`INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,telegram_message_id,status,closes_at,first_team_id,second_team_id)
 VALUES($1,-883,$2,$3,11,'CLOSED',$4,$5,$6)`, poll.Value, m.ID.Value, key, played, m.SecondTeam.ID.Value, m.FirstTeam.ID.Value)
		exec("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES($1,0,0,2),($1,1,1,2),($1,2,2,0)", poll.Value)
		exec("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) VALUES($1,101,$2,$3),($1,102,0,$3)", poll.Value, []int{2, 1, 0, 0, 2, 0}[i], played.Add(-time.Minute))
		if i == 0 || i == 1 {
			exec("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at)VALUES($1,102,2,'EXACT_SCORE',$2)", poll.Value, played)
		}
		if i == 1 || i == 2 || i == 3 {
			kind, points := "EXACT_SCORE", 2
			if i == 1 {
				kind, points = "OUTCOME", 1
			}
			exec("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at)VALUES($1,101,$2,$3,$4)", poll.Value, points, kind, played)
		}
		if i != 5 {
			exec("INSERT INTO match_settlement(poll_id,result_hash,settled_at)VALUES($1,'done',$2)", poll.Value, played)
		}
	}
	id, user := common.ChatID{Value: -883}, common.UserID{Value: 101}
	repo := pg.NewScoringRepository(pool)
	read := func(game competition.GameCode, actor common.UserID) scoring.PlayerProgress {
		t.Helper()
		report, err := repo.PlayerProgress(ctx, &id, actor, game, now)
		if err != nil || len(report.Days) != 70 {
			t.Fatalf("progress: %v", err)
		}
		return report
	}
	exec("UPDATE telegram_user SET timezone='Europe/Berlin' WHERE id=101")
	aggregate, err := repo.PlayerProgress(ctx, nil, user, "", now)
	if err != nil || aggregate.Records.Predictions != 5 || aggregate.Records.ActiveDays != 4 || aggregate.Days[69].Rank != 0 || aggregate.Timezone != "Europe/Berlin" {
		t.Fatalf("aggregate history: %v", err)
	}
	day := time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC)
	first, cursor, err := repo.UserBetsDayPage(ctx, user, &id, "", "", 1, nil, day)
	if err != nil || len(first) != 1 || cursor == nil {
		t.Fatalf("day page: %v", err)
	}
	second, tail, err := repo.UserBetsDayPage(ctx, user, &id, "", "", 1, cursor, day)
	if err != nil || len(second) != 1 || tail != nil || first[0].MatchID == second[0].MatchID {
		t.Fatalf("day cursor: %v", err)
	}
	today, _, err := repo.UserBetsDayPage(ctx, user, nil, "", "", 5, nil, day.AddDate(0, 0, 1))
	if err != nil || len(today) != 1 {
		t.Fatalf("local date or pending settlement: %v", err)
	}
	r := read(competition.GameCS2, user)
	if r.Timezone != "Europe/Berlin" || r.Records.Predictions != 5 || r.Records.ActiveDays != 4 || r.Records.LongestRun != 3 || r.Records.ExactRun != 2 || r.Records.BestPoints != 4 || r.Records.BestDay != "2026-03-29" {
		t.Fatalf("incorrect record totals: %+v", r.Records)
	}
	if r.Days[0].Rank != 2 || r.Days[67].Rank != 2 || r.Days[68].Date != "2026-03-29" || r.Days[68].Predictions != 2 || r.Days[68].Exact != 2 || r.Days[68].Rank != 1 || r.Days[69].Rank != 1 || r.Days[69].Correct != 0 {
		t.Fatal("opening balance, local date or rank")
	}
	exec("UPDATE match_poll SET status='CANCELLED' WHERE telegram_poll_id='progress-1'")
	r = read("", user)
	if r.Records.Predictions != 4 || r.Records.LongestRun != 2 || r.Days[69].Rank != 1 {
		t.Fatal("cancellation or dense tie")
	}
	exec("UPDATE score_award SET kind='OUTCOME' WHERE user_id=101")
	if read("", user).Days[69].Rank != 1 {
		t.Fatal("points should win")
	}
	exec("UPDATE score_award SET points=4 WHERE user_id=102")
	if read("", user).Days[69].Rank != 2 {
		t.Fatal("exact tie rule")
	}
	exec("UPDATE telegram_chat SET exact_tiebreak=false WHERE id=-883")
	if read("", user).Days[69].Rank != 1 {
		t.Fatal("shared place")
	}
	exec("UPDATE esport_match SET first_score=0,second_score=2 WHERE external_id='progress-2'")
	if read("", user).Records.ExactRun != 1 {
		t.Fatal("stale exact run")
	}
	if read(competition.GameDota2, user).Records.Predictions != 0 || read("", common.UserID{Value: 103}).Days[69].Rank != 0 {
		t.Fatal("out of scope")
	}
}
