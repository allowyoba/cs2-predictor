//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/app"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func TestSettlementAlignsOnlyVerifiedProviderAliases(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	settlements := pg.NewSettlementRepository(pool)
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Major", ExternalID: "major", Provider: "PANDASCORE", Status: competition.EventRunning}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	known := competition.Team{ID: common.NewTeamID(), Name: "BetBoom Team", ExternalID: "133458"}
	alias := competition.Team{ID: common.NewTeamID(), Name: "BB Team", ExternalID: "139564"}
	unrelated := competition.Team{ID: common.NewTeamID(), Name: "BB Team", ExternalID: "unverified"}
	astralis := competition.Team{ID: common.NewTeamID(), Name: "Astralis", ExternalID: "3209"}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	now := time.Now().UTC()
	started := now.Add(-time.Hour)
	match := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "final", Status: competition.MatchFinished, Format: format, ScheduledAt: &started, FirstTeam: &astralis, SecondTeam: &alias, Score: &competition.MatchScore{First: 1, Second: 2}, Maps: []competition.MapScore{{Position: 1, First: 9, Second: 13}}}
	prior := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "earlier", Status: competition.MatchRunning, Format: format, FirstTeam: &known, SecondTeam: &unrelated}
	for _, m := range []competition.Match{match, prior} {
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := settlements.AlignVerifiedTeamAliases(ctx, match, known.ID, astralis.ID)
	if err != nil || !ok || *got.Score != (competition.MatchScore{First: 2, Second: 1}) || got.Maps[0].First != 13 {
		t.Fatalf("reversed alias alignment = %+v, %v, %v", got, ok, err)
	}
	got, ok, err = settlements.AlignVerifiedTeamAliases(ctx, match, astralis.ID, known.ID)
	if err != nil || !ok || *got.Score != *match.Score {
		t.Fatalf("same-order alias alignment = %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := settlements.AlignVerifiedTeamAliases(ctx, match, astralis.ID, unrelated.ID); err != nil || ok {
		t.Fatalf("unverified namesake must not match: ok=%v err=%v", ok, err)
	}

	clock := common.FixedClock(now)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	scores := pg.NewScoringRepository(pool)
	chatID := common.ChatID{Value: -1817163}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleEN, Active: true, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Status: prediction.PollClosed,
		FirstTeamID: known.ID, SecondTeamID: astralis.ID, ClosesAt: now,
		Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2, Second: 1}}}}
	if _, err := polls.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	if err := polls.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: common.UserID{Value: 41}, DisplayName: "Voter", OptionIndex: 0, VotedAt: started.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if ready, err := scores.EventSettlementsReady(ctx, chatID, event.ID); err != nil || ready {
		t.Fatalf("recap skipped an unsettled alias poll: ready=%v err=%v", ready, err)
	}
	tx := func(ctx context.Context, work func(context.Context) error) error { return pg.RunInTx(ctx, pool, work) }
	service := app.NewResultSettlementService(polls, scores, settlements, scoring.NewService(polls, scores, clock), pg.NewOutbox(pool), clock, tx)
	if count, err := service.Settle(ctx, event, match); err != nil || count != 1 {
		t.Fatalf("settled polls=%d err=%v", count, err)
	}
	if count, err := service.Settle(ctx, event, match); err != nil || count != 0 {
		t.Fatalf("repeated settlement: polls=%d err=%v", count, err)
	}
	var anchored common.TeamID
	var award string
	var notifications int
	if err := pool.QueryRow(ctx, `SELECT p.first_team_id,
		(SELECT kind FROM score_award WHERE poll_id=p.id),
		(SELECT count(*) FROM outbox_event WHERE aggregate_id=p.id::text AND event_type='telegram.match-result')
		FROM match_poll p WHERE p.id=$1`, poll.ID.Value).Scan(&anchored.Value, &award, &notifications); err != nil {
		t.Fatal(err)
	}
	if anchored != alias.ID || award != "EXACT_SCORE" || notifications != 1 {
		t.Fatalf("team=%v award=%s notifications=%d", anchored, award, notifications)
	}

	poll.FirstTeamID = alias.ID
	result, exists, err := settlements.Result(ctx, poll.ID)
	if err != nil || !exists {
		t.Fatalf("read settled result: exists=%v err=%v", exists, err)
	}
	if current, err := settlements.ClosedPollSettlementCurrent(ctx, poll, result); err != nil || !current {
		t.Fatalf("unchanged closed poll: current=%v err=%v", current, err)
	}
	if err := polls.QueueVoteRecount(ctx, poll.ID); err != nil {
		t.Fatal(err)
	}
	if current, err := settlements.ClosedPollSettlementCurrent(ctx, poll, result); err != nil || current {
		t.Fatalf("poll with vote recount: current=%v err=%v", current, err)
	}
	if count, err := service.Settle(ctx, event, match); err != nil || count != 1 {
		t.Fatalf("required vote recount skipped: polls=%d err=%v", count, err)
	}
}
