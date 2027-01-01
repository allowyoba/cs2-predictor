//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestMajorFinalStandingsScopeAndAwardReplacement(t *testing.T) {
	for _, game := range []competition.GameCode{competition.GameCS2, competition.GameDota2} {
		t.Run(string(game), func(t *testing.T) { checkFinalStandings(t, game) })
	}
}
func checkFinalStandings(t *testing.T, game competition.GameCode) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scores := pg.NewScoringRepository(pool)
	settlements := pg.NewSettlementRepository(pool)
	chatID := common.ChatID{Value: -83008}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Major chat", Locale: common.LocaleEN, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: "final-scope-event", Name: "Test Major",
		Game: game, Provider: "PANDASCORE", Status: competition.EventFinished,
	})
	if err != nil {
		t.Fatal(err)
	}
	if on, err := chats.MajorFinalEnabled(ctx, chatID, event.ID); err != nil || on {
		t.Fatalf("default option = %t, %v", on, err)
	}
	if err := chats.SetMajorFinalEnabled(ctx, chatID, event.ID, true); err != nil {
		t.Fatal(err)
	}
	if on, err := chats.MajorFinalEnabled(ctx, common.ChatID{Value: -83009}, event.ID); err != nil || on {
		t.Fatalf("another chat option = %t, %v", on, err)
	}

	if layout, err := chats.MajorFinalLayout(ctx, chatID, event.ID); err != nil || layout != scoring.MajorFinalCompact {
		t.Fatalf("default layout = %v, %v", layout, err)
	}
	for _, layout := range []scoring.MajorFinalLayout{scoring.MajorFinalFull, scoring.MajorFinalFocus, scoring.MajorFinalCompact} {
		if updated, err := chats.SetMajorFinalLayout(ctx, chatID, event.ID, layout); err != nil || !updated {
			t.Fatalf("set layout %v: %t, %v", layout, updated, err)
		}
		if got, err := chats.MajorFinalLayout(ctx, chatID, event.ID); err != nil || got != layout {
			t.Fatalf("layout = %v, want %v: %v", got, layout, err)
		}
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	player := common.UserID{Value: 83008}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	var options []prediction.Option
	for i, score := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: score})
	}
	var last common.PollID
	var pollIDs []common.PollID
	stages := []string{"Stage 1", "Stage 2", "Stage 3", "Playoffs"}
	if game == competition.GameDota2 {
		stages = []string{"Last Chance Qualifier", "Group A", "Playoffs", "Playoffs"}
	}
	for i, stage := range stages {
		round := competition.PlayoffRound{}
		if stage == "Playoffs" {
			round.Code = "grand_final"
			if i == 2 {
				round.Code = "lower_final"
			}
		}
		key := fmt.Sprintf("final-scope-%d", i)
		match, err := catalog.SaveMatch(ctx, competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: key, Stage: &stage, StageExternalID: &key, Round: round,
			FirstTeam:   &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: key + "-a"},
			SecondTeam:  &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: key + "-b"},
			ScheduledAt: &now, Status: competition.MatchFinished, Format: format, Score: &competition.MatchScore{First: 2},
		})
		if err != nil {
			t.Fatal(err)
		}
		poll, err := predictions.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Options: options,
			Status: prediction.PollClosed, ClosesAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: player, OptionIndex: 0, DisplayName: "Player", VotedAt: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := scores.ReplaceAwards(ctx, poll.ID, []scoring.Award{{PollID: poll.ID, UserID: player, Points: i + 1, Kind: scoring.AwardExactScore, AwardedAt: now}}); err != nil {
			t.Fatal(err)
		}
		last = poll.ID
		pollIDs = append(pollIDs, poll.ID)
		if i != len(stages)-1 {
			if err := settlements.MarkSettled(ctx, poll.ID, scoring.SettlementResult{Hash: "settled"}, now); err != nil {
				t.Fatal(err)
			}
		}
	}

	checkBoard := func(period scoring.StatsPeriod, points, count int) {
		t.Helper()
		rows, err := scores.Leaderboard(ctx, chatID, period)
		if err != nil || len(rows) != 1 || rows[0].Points != points || rows[0].Predictions != count {
			t.Fatalf("board points=%d predictions=%d: %+v, %v", points, count, rows, err)
		}
	}
	checkBoard(scoring.ForEvent(event.ID), 10, 4)
	checkBoard(scoring.ForMajorFinal(event.ID), 3, 1)
	if ready, err := chats.MajorFinalReady(ctx, chatID, event.ID); err != nil || ready {
		t.Fatalf("settlement pending: ready=%t, %v", ready, err)
	}
	blockers, err := chats.MajorFinalBlockers(ctx, chatID, event.ID)
	if err != nil || len(blockers) != 1 || blockers[0].Stage != "Playoffs" || blockers[0].Unmapped {
		t.Fatalf("missing playoff diagnostic: %+v, %v", blockers, err)
	}
	outbox := pg.NewOutbox(pool)
	clock := &oddsTestClock{now: now}
	completion := app.NewEventCompletionService(catalog, pg.NewSubscriptionRepository(pool), chats, scores, nil, outbox,
		clock, func(ctx context.Context, work func(context.Context) error) error {
			return pg.RunInTx(ctx, pool, work)
		}, nil).WithSwitches(chats)
	completion.MajorFinal = chats
	completion.PollAudience = predictions
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatNotifyEventFinished), true); err != nil {
		t.Fatal(err)
	}
	readyChat := common.ChatID{Value: -83010}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: readyChat, Locale: common.LocaleEN, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	lastPoll, err := predictions.FindPoll(ctx, last)
	if err != nil || lastPoll == nil {
		t.Fatalf("find last poll: %+v, %v", lastPoll, err)
	}
	readyPoll, err := predictions.SavePoll(ctx, prediction.Poll{
		ID: common.NewPollID(), ChatID: readyChat, MatchID: lastPoll.MatchID, Options: options,
		Status: prediction.PollClosed, ClosesAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: readyPoll.ID, UserID: player, OptionIndex: 0, DisplayName: "Player", VotedAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := settlements.MarkSettled(ctx, readyPoll.ID, scoring.SettlementResult{Hash: "settled"}, now); err != nil {
		t.Fatal(err)
	}
	completion.MajorFinal = nil
	if err := completion.Complete(ctx, event); err != nil {
		t.Fatal(err)
	}
	if _, completed, err := scores.EventCompletion(ctx, chatID, event.ID); err != nil || completed {
		t.Fatalf("ordinary recap was finalized before the last match settled: completed=%v, error=%v", completed, err)
	}
	if _, completed, err := scores.EventCompletion(ctx, readyChat, event.ID); err != nil || !completed {
		t.Fatalf("another chat's pending result held the ready recap: completed=%v, error=%v", completed, err)
	}
	completion.MajorFinal = chats
	if err := completion.Complete(ctx, event); err != nil {
		t.Fatal(err)
	}
	if awards, err := chats.FinalMVPs(ctx, player); err != nil || len(awards) != 0 {
		t.Fatalf("award before all polls were settled: %+v, %v", awards, err)
	}
	if err := settlements.MarkSettled(ctx, last, scoring.SettlementResult{Hash: "settled"}, now); err != nil {
		t.Fatal(err)
	}
	checkBoard(scoring.ForMajorFinal(event.ID), 7, 2)
	if ready, err := chats.MajorFinalReady(ctx, chatID, event.ID); err != nil || !ready {
		t.Fatalf("all settled: ready=%t, %v", ready, err)
	}
	for range 2 {
		if err := completion.Complete(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	if awards, err := chats.FinalMVPs(ctx, player); err != nil || len(awards) != 1 || awards[0].EventName != event.Name {
		t.Fatalf("duplicate or missing award: %+v, %v", awards, err)
	}
	raw, err := outbox.EventRecap(ctx, event.ID, chatID)
	if err != nil {
		t.Fatal(err)
	}
	var recap common.EventFinishedNotification
	if err := json.Unmarshal(raw, &recap); err != nil || len(recap.FinalMVPs) != 1 || recap.FinalMVPs[0].Points != 7 {
		t.Fatalf("final recap: %+v, %v", recap, err)
	}
	var recapCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM outbox_event WHERE aggregate_id=$1 AND event_type='telegram.event-finished'", event.ID.Value.String()).Scan(&recapCount); err != nil || recapCount != 1 {
		t.Fatalf("recap count: %d, %v", recapCount, err)
	}
	clock.now = now.AddDate(0, 1, 0)
	if err := scores.ReplaceAwards(ctx, last, []scoring.Award{{PollID: last, UserID: player, Points: 2, Kind: scoring.AwardExactScore, AwardedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := completion.Complete(ctx, event); err != nil {
		t.Fatal(err)
	}
	raw, err = outbox.EventRecap(ctx, event.ID, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &recap); err != nil || len(recap.FinalMVPs) != 1 || recap.FinalMVPs[0].Points != 5 {
		t.Fatalf("corrected final recap: %+v, %v", recap, err)
	}
	var activeRecaps, supersededRecaps int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE discarded_at IS NULL), count(*) FILTER(WHERE discarded_at IS NOT NULL)
		FROM outbox_event WHERE aggregate_id=$1 AND event_type='telegram.event-finished'`, event.ID.Value.String()).Scan(&activeRecaps, &supersededRecaps); err != nil || activeRecaps != 1 || supersededRecaps != 1 {
		t.Fatalf("correction did not replace pending recap: active=%d superseded=%d error=%v", activeRecaps, supersededRecaps, err)
	}
	var awardedAt time.Time
	err = pool.QueryRow(ctx, "SELECT awarded_at FROM event_medal WHERE chat_id=$1 AND event_id=$2 AND user_id=$3",
		chatID.Value, event.ID.Value, player.Value).Scan(&awardedAt)
	if err != nil || !awardedAt.Equal(now) {
		t.Fatalf("correction moved the medal to a different award date: %v, %v", awardedAt, err)
	}

	if game == competition.GameDota2 {
		return
	}
	if err := pg.MigrateDownTo(ctx, sharedDSN, 114); err != nil {
		t.Fatal(err)
	}
	if err := pg.Migrate(ctx, sharedDSN); err != nil {
		t.Fatal(err)
	}
	if err := completion.Complete(ctx, event); err != nil {
		t.Fatal(err)
	}
	before, ok, err := scores.EventCompletion(ctx, chatID, event.ID)
	if err != nil || !ok || before.StatsHash == "" {
		t.Fatalf("legacy completion was not upgraded: %+v, %v", before, err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM outbox_event WHERE aggregate_id=$1 AND event_type='telegram.event-finished'", event.ID.Value.String()).Scan(&recapCount); err != nil || recapCount != 2 {
		t.Fatalf("legacy upgrade repeated a recap: %d, %v", recapCount, err)
	}

	if err := predictions.RemoveVote(ctx, pollIDs[0], player); err != nil {
		t.Fatal(err)
	}
	if err := scores.ReplaceAwards(ctx, pollIDs[0], nil); err != nil {
		t.Fatal(err)
	}
	if err := scores.ReplaceAwards(ctx, pollIDs[1], []scoring.Award{{PollID: pollIDs[1], UserID: player, Points: 3, Kind: scoring.AwardExactScore, AwardedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_settlement SET needs_vote_recount=true WHERE poll_id=$1", last.Value); err != nil {
		t.Fatal(err)
	}
	queued, err := outbox.Enqueue(ctx, "EVENT_CHAT", event.ID.Value.String()+":"+chatID.String(), "telegram.event-recap-personal", `{"userId":42}`)
	if err != nil {
		t.Fatal(err)
	}
	var queuedAt time.Time
	if err := pool.QueryRow(ctx, "SELECT occurred_at FROM outbox_event WHERE id=$1", queued).Scan(&queuedAt); err != nil {
		t.Fatal(err)
	}
	if waiting, err := outbox.EventRecapAwaitingSettlement(ctx, queued, queuedAt); err != nil || !waiting {
		t.Fatalf("queued personal recap did not wait for its source chat: %v, %v", waiting, err)
	}
	if err := completion.Complete(ctx, event); err != nil {
		t.Fatal(err)
	}
	if result, _, err := scores.EventCompletion(ctx, chatID, event.ID); err != nil || result != before {
		t.Fatalf("recap updated before a pending recount: %+v, %v", result, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_settlement SET needs_vote_recount=false WHERE poll_id=$1", last.Value); err != nil {
		t.Fatal(err)
	}
	if waiting, err := outbox.EventRecapAwaitingSettlement(ctx, queued, queuedAt); err != nil || waiting {
		t.Fatalf("queued personal recap stayed blocked after settlement: %v, %v", waiting, err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM outbox_event WHERE id=$1 AND occurred_at=$2", queued, queuedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		WITH poll AS (
			UPDATE match_poll SET telegram_poll_id='recap-unrecovered-vote' WHERE id=$1 RETURNING telegram_poll_id
		)
		INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,display_name,received_at)
		SELECT telegram_poll_id,101,$2,0,'Voter',now() FROM poll`, last.Value, player.Value); err != nil {
		t.Fatal(err)
	}
	if err := completion.Complete(ctx, event); err != nil {
		t.Fatal(err)
	}
	if result, _, err := scores.EventCompletion(ctx, chatID, event.ID); err != nil || result != before {
		t.Fatalf("recap updated while buffered votes remained: %+v, %v", result, err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM early_telegram_vote WHERE telegram_poll_id='recap-unrecovered-vote'"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := completion.Complete(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	after, ok, err := scores.EventCompletion(ctx, chatID, event.ID)
	if err != nil || !ok || after.ResultHash != before.ResultHash || after.StatsHash == before.StatsHash {
		t.Fatalf("vote count change did not update only the stats digest: before=%+v after=%+v error=%v", before, after, err)
	}
	raw, err = outbox.EventRecap(ctx, event.ID, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &recap); err != nil || len(recap.Standings) != 1 || recap.Standings[0].Predictions != 3 || recap.Standings[0].Points != 8 {
		t.Fatalf("vote count correction missing from recap: %+v, %v", recap.Standings, err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM outbox_event WHERE aggregate_id=$1 AND event_type='telegram.event-finished'", event.ID.Value.String()).Scan(&recapCount); err != nil || recapCount != 3 {
		t.Fatalf("vote count correction should publish exactly once: %d, %v", recapCount, err)
	}

	for _, pollID := range pollIDs {
		if err := predictions.RemoveVote(ctx, pollID, player); err != nil {
			t.Fatal(err)
		}
		if err := scores.ReplaceAwards(ctx, pollID, nil); err != nil {
			t.Fatal(err)
		}
	}
	// The legacy replay fallback must not resurrect a recap already published.
	if _, err := pool.Exec(ctx, "UPDATE outbox_event SET published_at=now() WHERE aggregate_id=$1 AND event_type='telegram.event-finished' AND discarded_at IS NULL", event.ID.Value.String()); err != nil {
		t.Fatal(err)
	}
	if err := completion.Complete(ctx, event); err != nil {
		t.Fatal(err)
	}
	if medals, err := scores.MedalCounts(ctx, chatID); err != nil || len(medals) != 0 {
		t.Fatalf("medals survived removal of the last prediction: %+v, %v", medals, err)
	}
	if awards, err := chats.FinalMVPs(ctx, player); err != nil || len(awards) != 0 {
		t.Fatalf("final MVP survived removal of the last prediction: %+v, %v", awards, err)
	}
	if raw, err := outbox.EventRecap(ctx, event.ID, chatID); err != nil || len(raw) != 0 {
		t.Fatalf("obsolete recap could still be replayed: %q, %v", raw, err)
	}

	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: last, UserID: player, OptionIndex: 0, DisplayName: "Player", VotedAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := scores.ReplaceAwards(ctx, last, []scoring.Award{{PollID: last, UserID: player, Points: 2, Kind: scoring.AwardExactScore, AwardedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetDMReachable(ctx, player, true); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeUser, player.Value, string(common.NotifyEventRecaps), true); err != nil {
		t.Fatal(err)
	}
	completion.WithPersonalRecaps(chats)

	other := common.UserID{Value: 83011}
	if err := predictions.RemoveVote(ctx, readyPoll.ID, player); err != nil {
		t.Fatal(err)
	}
	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: readyPoll.ID, UserID: other, OptionIndex: 0, DisplayName: "Other", VotedAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, "ALTER TABLE outbox_event ADD CONSTRAINT fixture_reject_event_dm CHECK (event_type <> 'telegram.event-recap-personal')"); err != nil {
		t.Fatal(err)
	}
	if err := completion.Complete(ctx, event); err == nil || !strings.Contains(err.Error(), "fixture_reject_event_dm") {
		t.Fatalf("personal recap failure was not returned for retry: %v", err)
	}
	if medals, err := scores.MedalCounts(ctx, chatID); err != nil || len(medals) != 0 {
		t.Fatalf("failed recap transaction committed medals: %+v, %v", medals, err)
	}
	if medals, err := scores.MedalCounts(ctx, readyChat); err != nil || medals[other].Gold != 1 {
		t.Fatalf("failure prevented another chat from completing: %+v, %v", medals, err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE outbox_event DROP CONSTRAINT fixture_reject_event_dm"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := completion.Complete(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	var roomRecaps, personalRecaps int
	err = pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE event_type='telegram.event-finished'),
		count(*) FILTER(WHERE event_type='telegram.event-recap-personal') FROM outbox_event`).Scan(&roomRecaps, &personalRecaps)
	if err != nil || roomRecaps != 4 || personalRecaps != 1 {
		t.Fatalf("retry should publish each recap once: room=%d, personal=%d, error=%v", roomRecaps, personalRecaps, err)
	}
}

func TestFinalStageWindow(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, game := range []competition.GameCode{competition.GameCS2, competition.GameDota2} {
		event, err := catalog.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), ExternalID: "window-" + string(game), Name: "Cup", Game: game, Provider: "PANDASCORE", Status: competition.EventRunning})
		if err != nil {
			t.Fatal(err)
		}
		add := func(stage, round string, offset int) {
			t.Helper()
			at := now.Add(time.Duration(offset) * time.Hour)
			key := fmt.Sprintf("%s-%d", game, offset)
			_, err := catalog.SaveMatch(ctx, competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: key, Stage: &stage, StageExternalID: &key,
				Round: competition.PlayoffRound{Code: round}, ScheduledAt: &at, Status: competition.MatchNotStarted, Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 3}})
			if err != nil {
				t.Fatal(err)
			}
		}
		check := func(count int, offset int) {
			t.Helper()
			w, err := chats.FinalStageWindow(ctx, event.ID)
			if err != nil || w.Matches != count || (count == 0) != w.Deadline.IsZero() || count > 0 && (!w.Deadline.Equal(now.Add(time.Duration(offset)*time.Hour)) || w.StageThree != (game == competition.GameCS2)) {
				t.Fatalf("%s window %+v: %v", game, w, err)
			}
		}
		add("Last Chance Qualifier", "grand_final", -2)
		add("Group A", "", -1)
		add("Stage 3", "", 1)
		add("Playoffs", "lower_final", 2)
		add("Playoffs", "upper_final", 3)
		check(0, 0)
		add("Playoffs", "grand_final", 4)
		if game == competition.GameDota2 {
			check(3, 2)
		} else {
			check(4, 1)
		}
		add("Playoffs", "", 6)
		check(0, 0)
		if _, err := pool.Exec(ctx, "UPDATE esport_match SET status='POSTPONED',scheduled_at=NULL,playoff_round='lower_round_1' WHERE event_id=$1 AND scheduled_at=$2", event.ID.Value, now.Add(6*time.Hour)); err != nil {
			t.Fatal(err)
		}
		check(0, 0)
		if _, err := pool.Exec(ctx, "UPDATE esport_match SET status='CANCELLED' WHERE event_id=$1 AND status='POSTPONED'", event.ID.Value); err != nil {
			t.Fatal(err)
		}
		add("Unknown", "", 5)
		check(0, 0)
		if _, err := pool.Exec(ctx, "UPDATE esport_match SET status='CANCELLED' WHERE event_id=$1 AND scheduled_at=$2", event.ID.Value, now.Add(5*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "UPDATE esport_match SET status='RUNNING' WHERE event_id=$1 AND playoff_round='lower_final'", event.ID.Value); err != nil {
			t.Fatal(err)
		}
		check(0, 0)
	}
}
