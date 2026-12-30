//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/donation"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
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
	match := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "follow-match", FirstTeam: &a, SecondTeam: &b, ScheduledAt: &now, Status: competition.MatchNotStarted, Format: format}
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
	checkSchedule := func(want int) {
		t.Helper()
		scheduled, err := pg.NewScoringRepository(pool).SubscriptionSchedule(ctx, cid, competition.GameCS2, now.Add(-time.Hour), 100, true)
		if err != nil || len(scheduled) != want || (want > 0 && scheduled[0].MatchID != match.ID) {
			t.Fatalf("want %d followed matches in schedule, got %+v: %v", want, scheduled, err)
		}
		matches, err := catalog.FindChatMatches(ctx, cid, competition.GameCS2, now.Add(-time.Hour), 10)
		if err != nil || len(matches) != want || (want > 0 && matches[0].ID != match.ID) {
			t.Errorf("wrong Telegram schedule after roster update: got %d, want %d, error=%v", len(matches), want, err)
		}
	}
	checkSchedule(1)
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
	odds := pg.NewOddsRepository(pool)
	policy := prediction.DefaultOddsPolicy()
	policy.Enabled, policy.Mode = true, prediction.OddsWait
	if err := odds.SetOddsPolicy(ctx, cid, policy); err != nil {
		t.Fatal(err)
	}
	checkOddsAudience := func(want int) {
		t.Helper()
		at := now.Add(-time.Hour)
		if work, err := odds.OddsWork(ctx, at); err != nil || len(work) != want {
			t.Fatalf("odds work: %+v, %v", work, err)
		}
		if pubs, err := catalog.DuePollPublications(ctx, at, at); err != nil || len(pubs) != want {
			t.Fatalf("odds publications: %+v, %v", pubs, err)
		}
	}
	checkOddsAudience(1)
	if err := rosters.ReplaceRoster(ctx, a.ID, nil); err != nil {
		t.Fatal(err)
	}
	checkSchedule(0)
	checkOddsAudience(0)
	teamFollow, err := targets.SubscribeTarget(ctx, subscription.TargetSubscription{
		ChatID: cid, Kind: subscription.TargetTeam, TargetID: a.ID.Value.String(), SubscribedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := targets.RecordFollowMatch(ctx, teamFollow, match.ID); err != nil {
		t.Fatal(err)
	}
	checkOddsAudience(1)
	if err := chats.SetEnabledGames(ctx, cid, []competition.GameCode{competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	checkOddsAudience(0)
	checkSchedule(0)
	if err := chats.SetEnabledGames(ctx, cid, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	checkSchedule(1)
	if _, err := pool.Exec(ctx, `
		INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) VALUES($1,$2,$3,true)
	`, cid.Value, event.ID.Value, now); err != nil {
		t.Fatal(err)
	}
	checkSchedule(1)
	if _, err := pool.Exec(ctx, `DELETE FROM event_subscription WHERE chat_id=$1 AND event_id=$2`, cid.Value, event.ID.Value); err != nil {
		t.Fatal(err)
	}
	if err := targets.UnsubscribeTarget(ctx, cid, teamFollow.Kind, teamFollow.TargetID); err != nil {
		t.Fatal(err)
	}
	checkOddsAudience(0)
	match.Status = competition.MatchFinished
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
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

func TestFollowModePersistsAcrossRepeatedAndResumedSubscriptions(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	rosters := pg.NewRosterRepository(pool)
	targets := pg.NewTargetSubscriptionRepository(pool)
	chatID := common.ChatID{Value: -7001}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Active: true, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	team := competition.Team{ID: common.NewTeamID(), Name: "Follow team", ExternalID: "mode-team"}
	if _, err := catalog.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, ExternalID: "mode-event", Name: "Mode cup", Status: competition.EventUpcoming, Provider: "PANDASCORE"}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
		SELECT $1,g.id,p.id,$2,$3 FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE' RETURNING id`,
		team.ID.Value, team.ExternalID, team.Name).Scan(&team.ID.Value); err != nil {
		t.Fatal(err)
	}
	player, err := rosters.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "mode-player", competition.Player{Nickname: "Follow player"})
	if err != nil {
		t.Fatal(err)
	}
	for kind, id := range map[subscription.TargetKind]string{subscription.TargetTeam: team.ID.Value.String(), subscription.TargetPlayer: player.ID.Value.String()} {
		t.Run(string(kind), func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			sub := subscription.TargetSubscription{ChatID: chatID, Kind: kind, TargetID: id, SubscribedAt: now}
			initial, err := targets.SubscribeTarget(ctx, sub)
			if err != nil || initial.Mode != subscription.OfferAndMatches {
				t.Fatalf("new follow: %+v, %v", initial, err)
			}
			toggled, err := targets.SetTargetMode(ctx, chatID, kind, id, subscription.MatchesOnly)
			if err != nil || toggled == nil || toggled.Mode != subscription.MatchesOnly {
				t.Fatalf("switch to matches-only: %+v, %v", toggled, err)
			}
			if again, err := targets.SetTargetMode(ctx, chatID, kind, id, subscription.MatchesOnly); err != nil || again != nil {
				t.Fatal("duplicate setting changed a follow")
			}
			for _, mode := range []subscription.FollowMode{subscription.OfferAndMatches, subscription.MatchesOnly} {
				type result struct {
					changed bool
					err     error
				}
				results := make(chan result, 6)
				for range 6 {
					go func() {
						row, err := targets.SetTargetMode(ctx, chatID, kind, id, mode)
						results <- result{changed: row != nil, err: err}
					}()
				}
				changes := 0
				for range 6 {
					r := <-results
					if r.err != nil {
						t.Error(r.err)
					}
					if r.changed {
						changes++
					}
				}
				if changes != 1 {
					t.Fatalf("expected one successful update for %s, got %d", mode, changes)
				}
			}
			sub.SubscribedAt = now.Add(time.Hour)
			repeated, err := targets.SubscribeTarget(ctx, sub)
			if err != nil || repeated.Mode != subscription.MatchesOnly || !repeated.SubscribedAt.Equal(now) {
				t.Fatalf("repeated follow changed mode or time: %+v, %v", repeated, err)
			}
			if err := targets.UnsubscribeTarget(ctx, chatID, kind, id); err != nil {
				t.Fatal(err)
			}
			if stale, err := targets.SetTargetMode(ctx, chatID, kind, id, subscription.OfferAndMatches); err != nil || stale != nil {
				t.Fatalf("stale button modified the inactive follow: %+v, %v", stale, err)
			}
			if followers, err := targets.SubscribersOf(ctx, kind, id); err != nil || len(followers) != 0 {
				t.Fatalf("unfollowed target still delivers: %+v, %v", followers, err)
			}
			resumed, err := targets.SubscribeTarget(ctx, sub)
			if err != nil || resumed.Mode != subscription.MatchesOnly || !resumed.SubscribedAt.Equal(sub.SubscribedAt) {
				t.Fatalf("resumed follow: %+v, %v", resumed, err)
			}
		})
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
