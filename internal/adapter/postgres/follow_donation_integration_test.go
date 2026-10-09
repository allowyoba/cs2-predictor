//go:build integration

package postgres_test

import (
	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/donation"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestDonationReceiptIsBoundAndIdempotent(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewDonationRepository(pool)
	invoice := donation.Invoice{ID: uuid.New(), UserID: common.UserID{Value: 7}, Stars: 50, CreatedAt: time.Now().UTC()}
	if err := repo.Create(ctx, invoice); err != nil {
		t.Fatal(err)
	}
	if err := repo.Paid(ctx, invoice.ID, common.UserID{Value: 8}, 50, "charge"); err != donation.ErrInvalid {
		t.Fatalf("wrong buyer: %v", err)
	}
	if err := repo.Paid(ctx, invoice.ID, invoice.UserID, 51, "charge"); err != donation.ErrInvalid {
		t.Fatalf("wrong amount: %v", err)
	}
	for range 2 {
		if err := repo.Paid(ctx, invoice.ID, invoice.UserID, 50, "charge"); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Paid(ctx, invoice.ID, invoice.UserID, 50, "another-charge"); err != donation.ErrInvalid {
		t.Fatalf("second payment: %v", err)
	}
	found, err := repo.Find(ctx, invoice.ID)
	if err != nil || found.ChargeID != "charge" {
		t.Fatalf("receipt: %+v %v", found, err)
	}
}

func TestFollowFeedAndAnnualStatsSurviveRosterChange(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	targets := pg.NewTargetSubscriptionRepository(pool)
	rosters := pg.NewRosterRepository(pool)
	cid := common.ChatID{Value: -123}
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	if _, err := chats.Save(ctx, chat.Settings{ChatID: cid, Active: true, Timezone: chat.DefaultTimezone}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, cid, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Follow Cup", ExternalID: "follow-event", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	a := competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "follow-a"}
	b := competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "follow-b"}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "follow-match", FirstTeam: &a, SecondTeam: &b, ScheduledAt: &now, Status: competition.MatchFinished, Format: format}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	player, err := rosters.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "follow-player", competition.Player{Nickname: "player"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rosters.ReplaceRoster(ctx, a.ID, []competition.RosterMember{{Player: player}}); err != nil {
		t.Fatal(err)
	}
	sub := subscription.TargetSubscription{ChatID: cid, Kind: subscription.TargetPlayer, TargetID: player.ID.Value.String(), TargetName: "player", SubscribedAt: now, Active: true, Mode: subscription.MatchesOnly}
	if _, err := targets.SubscribeTarget(ctx, sub); err != nil {
		t.Fatal(err)
	}
	ids, err := targets.CandidateEventIDs(ctx)
	if err != nil || len(ids) != 1 || ids[0] != event.ID {
		t.Fatalf("discovery without tournament subscription: %v %v", ids, err)
	}
	followers, err := targets.FollowersForMatch(ctx, match.ID)
	if err != nil || len(followers) != 1 || followers[0].Mode != subscription.MatchesOnly {
		t.Fatalf("followers: %+v %v", followers, err)
	}
	for range 2 {
		if err := targets.RecordFollowMatch(ctx, sub, match.ID); err != nil {
			t.Fatal(err)
		}
	}
	preds := pg.NewPredictionRepository(pool)
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: cid, MatchID: match.ID, Status: prediction.PollClosed, ClosesAt: now, Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2, Second: 0}}}}
	if _, err := preds.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	event.Status = competition.EventFinished
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	ids, err = targets.CandidateEventIDs(ctx)
	if err != nil || len(ids) != 1 || ids[0] != event.ID {
		t.Fatalf("final match must still synchronize: %v %v", ids, err)
	}
	if err := rosters.ReplaceRoster(ctx, a.ID, nil); err != nil {
		t.Fatal(err)
	}
	followers, err = targets.FollowersForMatch(ctx, match.ID)
	if err != nil || len(followers) != 0 {
		t.Fatalf("former player still followed: %+v %v", followers, err)
	}
	user := common.UserID{Value: 7}
	if err := preds.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: user, OptionIndex: 0, DisplayName: "Voter", VotedAt: now}); err != nil {
		t.Fatal(err)
	}
	stats := pg.NewScoringRepository(pool)
	if err := stats.ReplaceAwards(ctx, poll.ID, []scoring.Award{{PollID: poll.ID, UserID: user, Points: 2, Kind: scoring.AwardExactScore, AwardedAt: now}}); err != nil {
		t.Fatal(err)
	}
	annual, err := stats.Leaderboard(ctx, cid, scoring.ForYear(2026).ForFollow(string(sub.Kind), sub.TargetID))
	if err != nil || len(annual) != 1 || annual[0].Points != 2 {
		t.Fatalf("annual ledger: %+v %v", annual, err)
	}
	other, err := stats.Leaderboard(ctx, cid, scoring.ForYear(2025).ForFollow(string(sub.Kind), sub.TargetID))
	if err != nil || len(other) != 0 {
		t.Fatalf("other year: %+v %v", other, err)
	}
}

func TestDonationLimitsCreationAndReservesOneCheckout(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewDonationRepository(pool)
	now := time.Now().UTC()
	user := common.UserID{Value: 7}
	invoice := donation.Invoice{ID: uuid.New(), UserID: user, Stars: 50, CreatedAt: now}
	if err := repo.Create(ctx, invoice); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		copy := invoice
		copy.ID = uuid.New()
		if err := repo.Create(ctx, copy); err != nil {
			t.Fatal(err)
		}
	}
	extra := invoice
	extra.ID = uuid.New()
	if err := repo.Create(ctx, extra); err != donation.ErrRateLimited {
		t.Fatalf("creation limit: %v", err)
	}
	for range 2 {
		accepted, err := repo.Approve(ctx, invoice.ID, user, 50, "query-one", now.Add(-time.Hour))
		if err != nil || !accepted {
			t.Fatalf("checkout: %v %v", accepted, err)
		}
	}
	accepted, err := repo.Approve(ctx, invoice.ID, user, 50, "query-two", now.Add(-time.Hour))
	if err != nil || accepted {
		t.Fatalf("second payment must not be approved: %v %v", accepted, err)
	}
}

func TestDonationInvoiceCleanupRetainsReceipts(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewDonationRepository(pool)
	now := time.Now().UTC()
	user := common.UserID{Value: 7}
	extra := donation.Invoice{ID: uuid.New(), UserID: user, Stars: 50, CreatedAt: now.Add(-10 * 24 * time.Hour)}
	extra.ID = uuid.New()
	extra.CreatedAt = now.Add(-10 * 24 * time.Hour)
	if err := repo.Create(ctx, extra); err != nil {
		t.Fatal(err)
	}
	if err := repo.Paid(ctx, extra.ID, user, 50, "retained-receipt"); err != nil {
		t.Fatal(err)
	}
	unpaid := extra
	unpaid.ID = uuid.New()
	if err := repo.Create(ctx, unpaid); err != nil {
		t.Fatal(err)
	}
	deleted, err := pg.NewRetentionRepository(pool).DeleteUnpaidInvoicesBefore(ctx, now.Add(-7*24*time.Hour))
	if err != nil || deleted != 1 {
		t.Fatalf("expiry: %d %v", deleted, err)
	}
	paid, err := repo.Find(ctx, extra.ID)
	if err != nil || paid == nil || paid.ChargeID != "retained-receipt" {
		t.Fatalf("receipt lost: %+v %v", paid, err)
	}
}
