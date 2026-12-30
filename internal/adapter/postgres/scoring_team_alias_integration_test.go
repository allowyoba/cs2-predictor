//go:build integration

package postgres_test

import (
	"context"
	"log/slog"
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
	messageID := int64(42)
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Status: prediction.PollClosed,
		FirstTeamID: unrelated.ID, SecondTeamID: astralis.ID, ClosesAt: now, TelegramMessageID: &messageID,
		Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2, Second: 1}}}}
	if _, err := polls.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	if err := polls.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: common.UserID{Value: 41}, DisplayName: "Voter", OptionIndex: 0, VotedAt: started.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	tx := func(ctx context.Context, work func(context.Context) error) error { return pg.RunInTx(ctx, pool, work) }
	outbox := pg.NewOutbox(pool)
	service := app.NewResultSettlementService(polls, scores, settlements, scoring.NewService(polls, scores, clock), outbox, clock, tx)
	subscriptions := pg.NewSubscriptionRepository(pool)
	syncer := app.CompetitionSynchronization{
		Catalog: catalog, Predictions: prediction.NewService(polls, nil, clock), Settlement: service, Clock: clock,
		EventCompletion: app.NewEventCompletionService(catalog, subscriptions, chats, scores, nil, outbox, clock, tx, nil),
		Lock:            pg.NewClusterLock(pool), Log: slog.Default(),
	}
	if n, err := catalog.RecoverMissingSettlements(ctx, 1); err != nil || n != 0 {
		t.Fatal("recovered an unverified namesake")
	}
	if err := catalog.QueueMatchSettlement(ctx, match.ID, true); err != nil {
		t.Fatal(err)
	}
	syncer.RetryPendingSettlements(ctx)
	var queued, settled bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pending_match_settlement WHERE match_id=$1),
		EXISTS(SELECT FROM match_settlement WHERE poll_id=$2)`, match.ID.Value, poll.ID.Value).Scan(&queued, &settled); err != nil || !queued || settled {
		t.Fatalf("unverified poll queued=%v settled=%v err=%v", queued, settled, err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO verified_provider_team_alias(provider_id,game_id,external_id,canonical_external_id)
		SELECT provider_id,game_id,external_id,$2 FROM team WHERE id=$1`, unrelated.ID.Value, known.ExternalID); err != nil {
		t.Fatal(err)
	}
	if ready, err := scores.EventSettlementsReady(ctx, chatID, event.ID); err != nil || ready {
		t.Fatalf("recap skipped an unsettled alias poll: ready=%v err=%v", ready, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE pending_match_settlement SET retry_at=now() WHERE match_id=$1", match.ID.Value); err != nil {
		t.Fatal(err)
	}
	syncer.RetryPendingSettlements(ctx)
	if err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pending_match_settlement WHERE match_id=$1)", match.ID.Value).Scan(&queued); err != nil || queued {
		t.Fatalf("verified poll still queued=%v err=%v", queued, err)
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
