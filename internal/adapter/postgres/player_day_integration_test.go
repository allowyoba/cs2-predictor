//go:build integration

package postgres_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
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
	run(`INSERT INTO poll_market_preview(poll_id,first_team_id,second_team_id,scheduled_at,quote,allow_late)
 SELECT id,first_team_id,second_team_id,closes_at,
 jsonb_build_object('observedAt',$2::timestamptz,'fixtureId','fixture','bookmaker','demo','formatKind','BEST_OF','formatSize',3,
 'prices','{"2:0":225,"2:1":350,"1:2":450,"0:2":570}'::jsonb),false
 FROM match_poll WHERE id=$1`, poll.Value, now)
	run(`INSERT INTO poll_internal_odds_snapshot(poll_id,snapshot) VALUES($1,'{"probabilities":{"2:0":0.5,"2:1":0.25,"1:2":0.15,"0:2":0.1}}')`, poll.Value)
	prices := func(provider, model bool) {
		t.Helper()
		entries, err := repo.OpenPredictions(ctx, user, "", groups, now)
		if err != nil || len(entries) != 1 {
			t.Fatalf("open poll: %v", err)
		}
		got := entries[0]
		if provider || model {
			if len(got.Rows) != 4 || got.Rows[0].Score != "2:0" || provider != (got.Rows[0].Market == "2.25") ||
				model != (got.Rows[0].Model == "2.00") || provider != (got.Source != "") {
				t.Fatal("wrong price table")
			}
			for _, row := range got.Rows {
				if provider != (row.Market != "") || model != (row.Model != "") {
					t.Fatal("partial price column")
				}
			}
		} else if len(got.Rows) != 0 || got.Source != "" {
			t.Fatal("unexpected preview")
		}
		if provider != strings.Contains(got.MarketPrices, "2:0 2.25") || model != strings.Contains(got.ModelPrices, "2:0 2.00") ||
			!provider && got.MarketPrices != "" || !model && got.ModelPrices != "" {
			t.Fatal("prices not in published order or source disabled")
		}
	}
	prices(false, false)
	run(`INSERT INTO notification_preference(scope,subject_id,kind,enabled) VALUES('chat',$1,'model_odds',true)`, id.Value)
	prices(false, true)
	run(`INSERT INTO notification_preference(scope,subject_id,kind,enabled) VALUES('chat',$1,'market_odds',true)`, id.Value)
	prices(true, true)
	run(`UPDATE poll_internal_odds_snapshot SET recorded_at=$2 WHERE poll_id=$1`, poll.Value, deadline)
	prices(true, false)
	run(`UPDATE poll_internal_odds_snapshot SET recorded_at=$2 WHERE poll_id=$1`, poll.Value, now)
	prices(true, true)
	run(`UPDATE notification_preference SET enabled=false WHERE subject_id=$1 AND kind='model_odds'`, id.Value)
	prices(true, false)
	run(`UPDATE poll_market_preview SET quote=quote||jsonb_build_object('observedAt',scheduled_at) WHERE poll_id=$1`, poll.Value)
	prices(false, false)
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
	run("UPDATE esport_match SET actual_started_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", now.Add(-time.Minute), poll.Value)
	if waiting := read(user).Waiting; len(waiting) != 1 || !waiting[0].Live || waiting[0].VotingOpen || waiting[0].PollClosed || waiting[0].Consensus != nil {
		t.Fatal("actual start must close voting actions without revealing consensus")
	}
	run("UPDATE esport_match SET actual_started_at=NULL WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", poll.Value)
	run("UPDATE esport_match SET scheduled_at=NULL WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", poll.Value)
	if waiting := read(user).Waiting; len(waiting) != 1 || waiting[0].PollClosed || waiting[0].VotingOpen || waiting[0].PollMessageID != nil || waiting[0].ScheduledAt != nil || waiting[0].Consensus != nil {
		t.Fatal("missing or stale pending prediction at unknown start")
	}
	run("UPDATE esport_match SET scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", deadline, poll.Value)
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
	run("UPDATE match_settlement SET needs_vote_recount=true WHERE poll_id=$1", poll.Value)
	d = read(user)
	if d.PointsToday != 0 || d.SettledToday != 0 || len(d.Results) != 0 || d.Standing.Predictions != 1 || d.Standing.Rank != 2 || d.Streak != 1 {
		t.Fatal("pending result included in daily totals")
	}
	pending, err := repo.UserBets(ctx, user, &id, 10)
	if err != nil || len(pending) == 0 || !pending[0].SettlementPending {
		t.Fatal("missing pending entry", err)
	}
	summary, err := repo.UserStatsSummary(ctx, user, scoring.AllTime())
	if err != nil || summary == nil || summary.Predictions != 1 || summary.Points != 0 {
		t.Fatal("pending result in profile", err)
	}
	chats, err := repo.UserChatStats(ctx, user)
	if err != nil || len(chats) != 1 || chats[0].Predictions != 1 || chats[0].Points != 0 {
		t.Fatal("pending result in group summary", err)
	}
	board, err := repo.Leaderboard(ctx, id, scoring.AllTime())
	if err != nil || len(board) < 2 || board[0].Points != 1 {
		t.Fatal("pending award in public ranking", err)
	}
	picks, err := repo.ScopedUserPredictions(ctx, user, "", &id, 10)
	if err != nil || len(picks) != 1 {
		t.Fatal("pending vote in form", err)
	}
	run("UPDATE match_settlement SET needs_vote_recount=false,revision=revision+1 WHERE poll_id=$1", poll.Value)
	run("DELETE FROM score_award WHERE poll_id=$1", poll.Value)
	d = read(user)
	if d.SettledToday != 1 || d.Standing.Predictions != 2 || d.PointsToday != 0 || len(d.Results) != 1 || !d.Results[0].Corrected {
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

func TestPollLinksUsePublishedOrderAndRejectStaleSchedules(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(time.Hour)
	id, user := common.ChatID{Value: -883}, common.UserID{Value: 101}
	if err := pg.NewChatRepository(pool).SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`UPDATE match_poll p SET closes_at=$1,telegram_message_id=42,topic_id=17,first_team_id=b.team_id,second_team_id=a.team_id
 FROM match_team a JOIN match_team b ON b.match_id=a.match_id AND b.position=2
 WHERE p.id=$2 AND p.match_id=a.match_id AND a.position=1`, deadline, poll.Value)
	run("UPDATE esport_match SET scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", deadline, poll.Value)
	run("UPDATE esport_match SET status='FINISHED',finished_at=$1,first_score=2,second_score=0 WHERE id IN (SELECT match_id FROM match_poll WHERE id<>$2)", now.Add(-time.Hour), poll.Value)
	repo := pg.NewScoringRepository(pool)
	var event common.EventID
	if err := pool.QueryRow(ctx, "SELECT m.event_id FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id=$1", poll.Value).Scan(&event.Value); err != nil {
		t.Fatal(err)
	}
	check := func(stage string, want bool) {
		t.Helper()
		verify := func(label string, rows []scoring.PendingPoll, err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			if !want {
				if len(rows) > 0 {
					t.Errorf("%s: %s kept an obsolete link", stage, label)
				}
				return
			}
			if len(rows) != 1 || rows[0].First != "B" || rows[0].Second != "A" || rows[0].MessageID != 42 || rows[0].TopicID == nil || *rows[0].TopicID != 17 {
				t.Errorf("%s: %s differs from the original poll", stage, label)
			}
		}
		day, err := repo.PlayerDay(ctx, user, id, now, time.UTC, 0)
		verify("day", day.Open, err)
		shared, err := repo.TopicPolls(ctx, id, now, 17)
		verify("topic", shared, err)
		shortcut, err := repo.PendingPolls(ctx, user, now, 5)
		verify("shortcut", shortcut, err)
		sub, err := pg.NewSubscriptionRepository(pool).SubscriptionOverview(ctx, id, event)
		if err != nil {
			t.Fatal(err)
		}
		if want {
			if len(sub.Polls) != 1 || sub.Polls[0].First != "B" || sub.Polls[0].Second != "A" || sub.Polls[0].MessageID != 42 || sub.Polls[0].TopicID == nil || *sub.Polls[0].TopicID != 17 {
				t.Errorf("%s: wrong subscription link", stage)
			}
		} else if len(sub.Polls) > 0 {
			t.Errorf("%s: obsolete subscription link", stage)
		}

		list, err := repo.SubscriptionSchedule(ctx, id, competition.GameCS2, now, 5, true)
		if err != nil {
			t.Fatal(err)
		}
		if want {
			if len(list) != 1 || list[0].MessageID == nil || *list[0].MessageID != 42 || list[0].TopicID == nil || *list[0].TopicID != 17 || list[0].First != "B" || list[0].Second != "A" {
				t.Errorf("%s: calendar differs from the original poll", stage)
			}
		} else if len(list) > 0 && (list[0].TopicID != nil || list[0].MessageID != nil) {
			t.Errorf("%s: calendar retained an obsolete link", stage)
		}
	}
	check("not subscribed", false)
	run("INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) SELECT p.chat_id,m.event_id,now(),true FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id=$1", poll.Value)
	check("reversed provider order", true)
	var match common.MatchID
	var first, second common.TeamID
	if err := pool.QueryRow(ctx, "SELECT match_id,first_team_id,second_team_id FROM match_poll WHERE id=$1", poll.Value).Scan(&match.Value, &first.Value, &second.Value); err != nil {
		t.Fatal(err)
	}
	links, err := pg.NewPredictionRepository(pool).PublishedPollLinksForChat(ctx, []common.MatchID{match}, id)
	if err != nil || len(links) != 1 || links[0].FirstTeamID != first || links[0].SecondTeamID != second {
		t.Fatal("group menu lost the published team order")
	}
	export, err := repo.SubscriptionSchedule(ctx, id, competition.GameCS2, now, 5, false)
	if err != nil || len(export) != 1 || export[0].First != "A" || export[0].Second != "B" || export[0].MessageID != nil {
		t.Fatal("calendar export followed poll metadata")
	}
	run("UPDATE esport_match SET scheduled_at=$1,status='POSTPONED' WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", deadline.Add(time.Hour), poll.Value)
	check("postponed", false)
	active, err := repo.ActivePredictions(ctx, common.UserID{Value: 102}, 5)
	if err != nil || len(active) != 1 || active[0].PollID != poll || active[0].VotingOpen || active[0].PollClosed || active[0].PollMessageID != nil || active[0].PollTopicID != nil {
		t.Error("postponed: active vote should remain without the obsolete link")
	}
	run("UPDATE match_poll SET closes_at=$1 WHERE id=$2", deadline.Add(time.Hour), poll.Value)
	check("updated date", true)
	run("UPDATE tournament_event SET status='FINISHED' WHERE id=$1", event.Value)
	check("finished tournament", false)
	active, err = repo.ActivePredictions(ctx, common.UserID{Value: 102}, 5)
	if err != nil || len(active) != 1 || active[0].VotingOpen || active[0].PollClosed {
		t.Error("finished event must preserve the pick without offering a vote")
	}
	run("UPDATE tournament_event SET status='RUNNING' WHERE id=$1", event.Value)
	check("event resumed", true)
	run("UPDATE esport_match SET actual_started_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", now, poll.Value)
	check("early start", false)
	run("UPDATE esport_match SET actual_started_at=NULL WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", poll.Value)
	run("UPDATE match_poll SET second_team_id=first_team_id WHERE id=$1", poll.Value)
	check("changed participants", false)
	run("UPDATE match_poll SET second_team_id=$2, status='CLOSED' WHERE id=$1", poll.Value, second.Value)
	active, err = repo.ActivePredictions(ctx, common.UserID{Value: 102}, 5)
	if err != nil || len(active) != 1 || active[0].VotingOpen || !active[0].PollClosed {
		t.Error("confirmed poll closure missing from active predictions")
	}
	polls := pg.NewPredictionRepository(pool)
	stored, err := polls.FindPoll(ctx, poll)
	if err != nil || stored == nil {
		t.Fatal("poll unavailable")
	}
	stored.TelegramMessageMissing = true
	if _, err := polls.SavePoll(ctx, *stored); err != nil {
		t.Fatal(err)
	}
	stored.TelegramMessageMissing = false
	if _, err := polls.SavePoll(ctx, *stored); err != nil {
		t.Fatal(err)
	}
	stored, err = polls.FindPoll(ctx, poll)
	if err != nil || stored == nil || !stored.TelegramMessageMissing || stored.TelegramMessageID == nil {
		t.Fatal("lost unavailable message marker or identity")
	}
	links, err = polls.PublishedPollLinksForChat(ctx, []common.MatchID{stored.MatchID}, id)
	if err != nil || len(links) != 0 {
		t.Fatal("missing message linked")
	}
	active, err = repo.ActivePredictions(ctx, common.UserID{Value: 102}, 5)
	if err != nil || len(active) != 1 || active[0].PollMessageID != nil || !active[0].PollClosed {
		t.Fatal("missing message link or vote state incorrect")
	}

}

type betweenPredictionReads struct {
	once   sync.Once
	change func()
}
type predictionReadKey struct{}

func (p *betweenPredictionReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.TrimSpace(data.SQL), "SELECT") {
		return context.WithValue(ctx, predictionReadKey{}, true)
	}
	return ctx
}
func (p *betweenPredictionReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(predictionReadKey{}) == true && data.Err == nil {
		p.once.Do(p.change)
	}
}

func TestPredictionSnapshotKeepsVotesInOneSection(t *testing.T) {
	for _, surface := range []string{"app", "private"} {
		t.Run(surface, func(t *testing.T) {
			pool, ctx, poll := pendingPollFixture(t)
			now := time.Now().UTC().Truncate(time.Second)
			deadline := now.Add(time.Hour)
			group, user := common.ChatID{Value: -883}, common.UserID{Value: 101}
			if err := pg.NewChatRepository(pool).SetEnabledGames(ctx, group, []competition.GameCode{competition.GameCS2}); err != nil {
				t.Fatal(err)
			}
			run := func(sql string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			run("UPDATE esport_match SET status='FINISHED' WHERE external_id='prior-reminder-match'")
			run(`WITH scheduled AS (UPDATE esport_match SET scheduled_at=$2
			 WHERE id=(SELECT match_id FROM match_poll WHERE id=$1) RETURNING event_id)
			 INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) SELECT -883,event_id,now(),true FROM scheduled`, poll.Value, deadline)
			run("UPDATE match_poll SET closes_at=$2,telegram_message_id=42,topic_id=17 WHERE id=$1", poll.Value, deadline)
			repo := pg.NewScoringRepository(pool)
			groups, err := repo.PredictionChats(ctx, user, competition.GameCS2, nil, now)
			if err != nil || len(groups) != 1 || groups[0] != group {
				t.Fatal("missing initial poll")
			}
			for _, ids := range [][]common.ChatID{nil, {}, {{Value: -885}}} {
				active, open, err := repo.PredictionsForChats(ctx, user, "", ids, now)
				if err != nil || len(active)+len(open) != 0 {
					t.Fatal("read unauthorized group")
				}
			}
			if all, err := repo.PredictionChats(ctx, user, competition.GameDota2, nil, now); err != nil || len(all) != 0 {
				t.Fatal("foreign game")
			}
			changed := false
			cfg := pool.Config()
			cfg.ConnConfig.Tracer = &betweenPredictionReads{change: func() {
				run("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) VALUES($1,$2,0,now())", poll.Value, user.Value)
				changed = true
			}}
			traced, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer traced.Close()
			reader := pg.NewScoringRepository(traced)
			if surface == "app" {
				active, open, err := reader.PredictionsForChats(ctx, user, competition.GameCS2, groups, now)
				if err != nil || len(active) != 0 || len(open) != 1 || open[0].MessageID != 42 {
					t.Fatal("inconsistent app sections")
				}
			} else {
				day, err := reader.PlayerDay(ctx, user, group, now, time.UTC, 0)
				if err != nil || len(day.Waiting) != 0 || len(day.Open) != 1 || day.Open[0].MessageID != 42 {
					t.Fatal("inconsistent private sections")
				}
			}
			if !changed {
				t.Fatal("vote was not inserted during the read")
			}
			groups, err = repo.PredictionChats(ctx, user, competition.GameCS2, &group, now)
			if err != nil || len(groups) != 1 || groups[0] != group {
				t.Fatal("missing active vote")
			}
			active, open, err := repo.PredictionsForChats(ctx, user, competition.GameCS2, groups, now)
			if err != nil || len(active) != 1 || !active[0].VotingOpen || active[0].PollID != poll || len(open) != 0 {
				t.Fatal("vote lost on refresh")
			}
			run("UPDATE esport_match SET scheduled_at=NULL WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", poll.Value)
			active, open, err = repo.PredictionsForChats(ctx, user, "", groups, now)
			if err != nil || len(active) != 1 || active[0].VotingOpen || active[0].PollClosed || active[0].PollMessageID != nil || len(open) != 0 {
				t.Fatal("undated match lost the pick or kept a stale link")
			}
			run("UPDATE event_subscription SET active=false WHERE chat_id=$1", group.Value)
			active, open, err = repo.PredictionsForChats(ctx, user, "", groups, now)
			if err != nil || len(active)+len(open) != 0 {
				t.Fatal("unsubscribe not applied")
			}
		})
	}
}
