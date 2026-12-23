//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

func TestPlayerDayUnansweredThenWaitingThenSettled(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(time.Hour)
	id, user := common.ChatID{Value: -883}, common.UserID{Value: 101}
	if err := pg.NewChatRepository(pool).SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	var event common.EventID
	if err := pool.QueryRow(ctx, "SELECT m.event_id FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id=$1", poll.Value).Scan(&event.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.NewSubscriptionRepository(pool).Subscribe(ctx, subscription.EventSubscription{ChatID: id, EventID: event, Active: true, SubscribedAt: now}); err != nil {
		t.Fatal(err)
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("UPDATE match_poll SET points_mode='series',closes_at=$1,telegram_message_id=42,topic_id=17 WHERE id=$2", deadline, poll.Value)
	run("UPDATE telegram_chat SET points_mode='exact' WHERE id=$1", id.Value)
	run("UPDATE esport_match SET series_kind='BEST_OF',series_size=3,scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", deadline, poll.Value)
	run(`UPDATE esport_match SET scheduled_at=$1,status='FINISHED',first_score=2,second_score=1,finished_at=$1 WHERE id IN (SELECT match_id FROM match_poll WHERE id<>$2)`, now.Add(-26*time.Hour), poll.Value)
	run("INSERT INTO match_settlement(poll_id,result_hash,settled_at) SELECT id,'test',$2 FROM match_poll WHERE id<>$1", poll.Value, now.Add(-25*time.Hour))
	run(`INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at)
 SELECT p.id,102,1,'OUTCOME',m.finished_at FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id<>$1`, poll.Value)
	repo := pg.NewScoringRepository(pool)
	groups, err := repo.PlayerGroups(ctx, user, now)
	if err != nil || len(groups) != 1 || groups[0] != id {
		t.Fatalf("missing group %v", err)
	}
	read := func(user common.UserID) scoring.PlayerDay {
		t.Helper()
		day, err := repo.PlayerDay(ctx, user, id, now, time.UTC, 0)
		if err != nil {
			t.Fatal(err)
		}
		return day
	}
	checkOpen := func(actor common.UserID, game competition.GameCode, expected bool) {
		t.Helper()
		candidates, err := repo.OpenPredictionGroups(ctx, actor, game, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		open, err := repo.OpenPredictions(ctx, actor, game, []common.ChatID{id}, now)
		if err != nil {
			t.Fatal(err)
		}
		if expected {
			if len(candidates) != 1 || candidates[0] != id || len(open) != 1 || open[0].TopicID == nil || *open[0].TopicID != 17 || open[0].Format.Label() != "BO3" || open[0].Game != competition.GameCS2 {
				t.Fatal("missing eligible pending prediction")
			}
		} else if len(candidates) != 0 || len(open) != 0 {
			t.Fatal("unexpected pending prediction")
		}
	}
	checkOpen(user, competition.GameCS2, true)
	checkOpen(user, competition.GameDota2, false)
	checkOpen(common.UserID{Value: 103}, "", false)
	checkOpen(common.UserID{Value: 104}, "", false)
	other := common.ChatID{Value: -884}
	if groups, err := repo.OpenPredictionGroups(ctx, user, "", &other, now); err != nil || len(groups) > 0 {
		t.Fatal("foreign scope")
	}
	run(`UPDATE match_poll p SET first_team_id=b.team_id,second_team_id=a.team_id FROM match_team a
 JOIN match_team b ON b.match_id=a.match_id AND b.position=2 WHERE p.id=$1 AND p.match_id=a.match_id AND a.position=1`, poll.Value)
	open, err := repo.OpenPredictions(ctx, user, "", groups, now)
	if err != nil || len(open) != 1 || open[0].PointsMode != competition.PointsSeries || open[0].First != "B" || open[0].Second != "A" {
		t.Fatal("poll order not preserved")
	}
	run("UPDATE match_poll SET first_team_id=NULL,second_team_id=NULL WHERE id=$1", poll.Value)
	d := read(user)
	if len(d.Open) != 1 || len(d.Waiting) != 0 || d.SettledToday != 0 || d.Standing.Rank != 2 {
		t.Fatal("unanswered or historical rank")
	}
	if len(read(common.UserID{Value: 103}).Open) != 0 {
		t.Fatal("queued early vote asked twice")
	}
	run("UPDATE esport_match SET scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", deadline.Add(time.Hour), poll.Value)
	checkOpen(user, "", false)
	if len(read(user).Open) != 0 {
		t.Fatal("obsolete deadline remained visible")
	}
	run("UPDATE esport_match SET scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", deadline, poll.Value)
	if err := pg.NewPredictionRepository(pool).SaveVote(ctx, prediction.Vote{UserID: user, DisplayName: "Player", PollID: poll, OptionIndex: 0, VotedAt: now}); err != nil {
		t.Fatal(err)
	}
	checkOpen(user, "", false)
	d = read(user)
	if len(d.Open) != 0 || len(d.Waiting) != 1 || d.Waiting[0].PointsMode != competition.PointsSeries || d.Waiting[0].Format.Size != 3 || len(d.Results) != 0 || d.Waiting[0].Consensus != nil {
		t.Fatal("accepted vote should wait privately")
	}
	run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", poll.Value)
	if waiting := read(user).Waiting; len(waiting) != 1 || waiting[0].Consensus == nil || !waiting[0].Consensus.Agreed {
		t.Fatal("closed vote missing")
	}
	run(`UPDATE esport_match SET status='FINISHED',first_score=2,second_score=0,finished_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)`, now, poll.Value)
	run("INSERT INTO match_settlement(poll_id,result_hash,settled_at) VALUES($1,'next',$2)", poll.Value, now)
	run(`INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at)
 SELECT p.id,101,3,'EXACT_SCORE',m.finished_at FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id=$1`, poll.Value)
	d = read(user)
	if d.PointsToday != 3 || d.SettledToday != 1 || d.Standing.Rank != 1 || d.Standing.PreviousRank == nil || *d.Standing.PreviousRank != 2 || d.Streak != 2 || d.Standing.AccuracyPercent() != 100 {
		t.Fatal("day boundary, rank, streak or accuracy")
	}
	if len(d.Results) != 1 || d.Results[0].Same != 2 || d.Results[0].Total != 2 || d.Results[0].Consensus == nil || !d.Results[0].Consensus.Agreed || len(d.Waiting) != 0 {
		t.Fatal("closed poll comparison")
	}
	history, err := repo.UserBets(ctx, user, &id, 10)
	if err != nil || len(history) < 1 || history[0].PointsMode != competition.PointsSeries || history[0].Format.Size != 3 {
		t.Fatal("archive lost published scoring")
	}
	page, _, err := repo.UserBetsPage(ctx, user, &id, "", "", 10, nil)
	if err != nil || len(page) < 1 || page[0].PointsMode != competition.PointsSeries || page[0].Format != history[0].Format {
		t.Fatal("paged archive lost published scoring")
	}
	run("UPDATE match_settlement SET revision=revision+1 WHERE poll_id=$1", poll.Value)
	run("DELETE FROM score_award WHERE poll_id=$1", poll.Value)
	d = read(user)
	if d.PointsToday != 0 || len(d.Results) != 1 || !d.Results[0].Corrected {
		t.Fatal("late correction missing")
	}
	third := common.NewTeamID()
	run(`INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT $1,game_id,provider_id,'third','C' FROM team LIMIT 1`, third.Value)
	run(`UPDATE match_poll p SET first_team_id=$2,second_team_id=mt.team_id
 FROM match_team mt WHERE p.id=$1 AND mt.match_id=p.match_id AND mt.position=2`, poll.Value, third.Value)
	d = read(user)
	if d.SettledToday != 0 || d.Standing.Predictions != 1 || len(d.Results) > 0 || d.Streak != 1 {
		t.Fatal("unmatched teams included in the day or rank")
	}
}
