//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOddsModeFreezeAndImmutablePrices(t *testing.T) {
	for _, mode := range []competition.PointsMode{competition.PointsCurrent, competition.PointsSeries} {
		t.Run(string(mode), func(t *testing.T) { checkOddsMode(t, mode) })
	}
}

func checkOddsMode(t *testing.T, pointsMode competition.PointsMode) {
	t.Helper()
	pool, ctx := newTestPool(t)
	odds := pg.NewOddsRepository(pool)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	chatID := common.ChatID{Value: -203}
	now := time.Now().UTC()
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "odds", PointsMode: pointsMode, Locale: common.LocaleRU, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "event", ExternalID: "odds-event", Provider: "PANDASCORE", Status: competition.EventRunning}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	mode, err := odds.FreezeOddsMode(ctx, chatID, event.ID)
	if err != nil || mode {
		t.Fatalf("default: %v %v", mode, err)
	}
	if err := odds.SetOddsEnabled(ctx, chatID, true); err != nil {
		t.Fatal(err)
	}
	mode, err = odds.FreezeOddsMode(ctx, chatID, event.ID)
	if err != nil || mode {
		t.Fatalf("late enable changed existing event: %v %v", mode, err)
	}
	event.ID = common.NewEventID()
	event.ExternalID = "odds-event-2"
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	mode, err = odds.FreezeOddsMode(ctx, chatID, event.ID)
	if err != nil || !mode {
		t.Fatalf("new event: %v %v", mode, err)
	}
	if err := odds.SetOddsEnabled(ctx, chatID, false); err != nil {
		t.Fatal(err)
	}
	mode, err = odds.FreezeOddsMode(ctx, chatID, event.ID)
	if err != nil || !mode {
		t.Fatalf("disable changed current event: %v %v", mode, err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "odds-match", Format: format, Status: competition.MatchFinished, ScheduledAt: &now, Score: &competition.MatchScore{First: 2}, FirstTeam: &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "odds-a"}, SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "odds-b"}}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	p := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: m.ID, Status: prediction.PollClosed, ClosesAt: now, Odds: &prediction.OddsSnapshot{FixtureID: "fixture", Bookmaker: "bookie", FormatKind: format.Kind, FormatSize: format.Size, Prices: map[string]int{"2:0": 164, "2:1": 300, "0:2": 300, "1:2": 300}}}
	p.FirstTeamID = m.FirstTeam.ID
	p.SecondTeamID = m.SecondTeam.ID
	for i, score := range format.PossibleScores() {
		p.Options = append(p.Options, prediction.Option{Index: i, Score: score})
	}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.Odds.Prices["2:0"] = 900
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	loaded, err := polls.FindPoll(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PointsMode != pointsMode {
		t.Fatal("odds replaced the chat scoring mode")
	}
	if loaded.Odds.Prices["2:0"] != 164 {
		t.Fatalf("snapshot changed: %+v", loaded.Odds)
	}
	for i := range 2 {
		if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: int64(i + 1)}, OptionIndex: i, DisplayName: "user", VotedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	svc := scoring.NewService(polls, pg.NewScoringRepository(pool), common.FixedClock(now))
	if _, err := svc.Settle(ctx, event, m, *loaded); err != nil {
		t.Fatal(err)
	}
	settlements := pg.NewSettlementRepository(pool)
	if err := settlements.MarkSettled(ctx, p.ID, scoring.SettlementResult{Hash: "2:0"}, now); err != nil {
		t.Fatal(err)
	}
	// A standard poll must contribute neither a stake nor an odds participant.
	regular := *loaded
	regular.ID = common.NewPollID()
	regular.Odds = nil
	other := m
	other.ID = common.NewMatchID()
	other.ExternalID = "standard-match"
	if _, err := catalog.SaveMatch(ctx, other); err != nil {
		t.Fatal(err)
	}
	regular.MatchID = other.ID
	if _, err := polls.SavePoll(ctx, regular); err != nil {
		t.Fatal(err)
	}
	var empty bool
	if err := pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM poll_odds_snapshot WHERE poll_id=$1)`, regular.ID.Value).Scan(&empty); err != nil || !empty {
		t.Fatalf("standard poll odds must be SQL NULL: %v %v", empty, err)
	}
	if err := polls.SaveVote(ctx, prediction.Vote{PollID: regular.ID, UserID: common.UserID{Value: 3}, OptionIndex: 0, VotedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Settle(ctx, event, other, regular); err != nil {
		t.Fatal(err)
	}
	if err := settlements.MarkSettled(ctx, regular.ID, scoring.SettlementResult{Hash: "2:0"}, now); err != nil {
		t.Fatal(err)
	}
	standard, err := pg.NewScoringRepository(pool).Leaderboard(ctx, chatID, scoring.ForEvent(event.ID))
	if err != nil || len(standard) != 3 || standard[0].Points != pointsMode.ExactAward(format) || standard[2].Points != 1 {
		t.Fatalf("standard scoring with odds: %v", err)
	}
	standings, err := odds.OddsLeaderboard(ctx, chatID, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(standings) != 2 || standings[0].Points != 640 || standings[1].Points != -1000 {
		t.Fatalf("net standings: %+v", standings)
	}
	for i, want := range []float64{64, -100, 0} {
		personal, err := pg.NewScoringRepository(pool).UserChatStatsForPeriod(ctx, common.UserID{Value: int64(i + 1)}, scoring.ForEvent(event.ID))
		if err != nil || len(personal) != 1 {
			t.Fatalf("personal odds %v rows %d", err, len(personal))
		}
		result := scoring.VirtualReturn(personal[0].OddsProfit, personal[0].OddsStakes)
		if i == 2 {
			if result != nil {
				t.Fatal("ordinary prediction counted")
			}
			continue
		}
		if result == nil || result.Stakes != 1 || result.ROI != want || result.Balance != want/100 {
			t.Fatalf("return %+v", result)
		}
	}
	m.Score = &competition.MatchScore{First: 2, Second: 1}
	if _, err := svc.Settle(ctx, event, m, *loaded); err != nil {
		t.Fatal(err)
	}
	standings, err = odds.OddsLeaderboard(ctx, chatID, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	if standings[0].UserID.Value != 2 || standings[0].Points != 2000 || standings[1].Points != -1000 {
		t.Fatalf("correction: %+v", standings)
	}
}

func TestOddsBudgetConcurrentReservationsAndMonthReset(t *testing.T) {
	pool, ctx := newTestPool(t)
	r := pg.NewOddsRepository(pool)
	now := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for range 20 {
		wg.Go(func() {
			ok, err := r.ReserveRequest(ctx, "test", now, 10, 7)
			if err != nil {
				t.Error(err)
			}
			if ok {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 7 {
		t.Fatalf("accepted %d", accepted.Load())
	}
	ok, err := r.ReserveRequest(ctx, "test", now.Add(24*time.Hour), 10, 7)
	if err != nil || !ok {
		t.Fatalf("month reset: %v %v", ok, err)
	}
}

func TestRankingTeamAndPlayerSurviveProviderAdoption(t *testing.T) {
	for _, names := range []struct{ ranked, provider string }{
		{"Imported Team", "Imported Team"},
		{"Imported Team", "  IMPORTED Team  "},
		{"  Imported Team  ", "imported team"},
	} {
		t.Run(names.ranked+"/"+names.provider, func(t *testing.T) {
			checkRankingTeamAndPlayerSurviveProviderAdoption(t, names.ranked, names.provider)
		})
	}
}

func checkRankingTeamAndPlayerSurviveProviderAdoption(t *testing.T, rankedName, providerName string) {
	t.Helper()
	pool, ctx := newTestPool(t)
	r := pg.NewEnrichmentRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	rosters := pg.NewRosterRepository(pool)
	identity := enrichment.TeamIdentity{Name: rankedName, Roster: []string{"player"}}
	id, err := r.ImportRankedTeam(ctx, enrichment.SourceHLTV, identity)
	if err != nil {
		t.Fatal(err)
	}
	ranked := enrichment.RankedTeam{Identity: identity, Source: enrichment.SourceHLTV, PublishedAt: time.Now()}
	rank := 20
	ranking := enrichment.NewTeamRanking(id, ranked)
	ranking.GlobalRank = &rank
	if err := r.SaveRanking(ctx, ranking); err != nil {
		t.Fatal(err)
	}
	if err := r.SaveIdentity(ctx, id, enrichment.SourceHLTV, "imported-team", identity.Name, enrichment.ConfidenceExactName); err != nil {
		t.Fatal(err)
	}
	if err := r.ImportRankingRoster(ctx, enrichment.SourceHLTV, enrichment.NewTeamRanking(id, ranked)); err != nil {
		t.Fatal(err)
	}
	members, err := rosters.Roster(ctx, id)
	if err != nil || len(members) != 1 {
		t.Fatalf("roster %+v %v", members, err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "adopt", ExternalID: "adopt", Provider: "PANDASCORE", Status: competition.EventUpcoming}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "adopt", Format: format, Status: competition.MatchNotStarted, FirstTeam: &competition.Team{ID: common.NewTeamID(), Name: providerName, ExternalID: "123"}}
	saved, err := catalog.SaveMatch(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FirstTeam.ID != id {
		t.Fatalf("lost canonical team: %v != %v", saved.FirstTeam.ID, id)
	}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatalf("second adoption: %v", err)
	}
	stored, err := r.FindRanking(ctx, id, enrichment.SourceHLTV)
	if err != nil || stored == nil || stored.GlobalRank == nil || *stored.GlobalRank != rank {
		t.Fatalf("ranking lost: %+v, %v", stored, err)
	}
	linked, err := r.FindTeamByExternalID(ctx, enrichment.SourceHLTV, "imported-team")
	if err != nil || linked == nil || *linked != id {
		t.Fatalf("identity lost: %v, %v", linked, err)
	}
	chats := pg.NewChatRepository(pool)
	chatID := common.ChatID{Value: -204}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "followers", Locale: common.LocaleRU, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, chatID, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	targets := pg.NewTargetSubscriptionRepository(pool)
	for _, sub := range []subscription.TargetSubscription{{ChatID: chatID, Kind: subscription.TargetTeam, TargetID: id.Value.String(), SubscribedAt: time.Now()}, {ChatID: chatID, Kind: subscription.TargetPlayer, TargetID: members[0].Player.ID.Value.String(), SubscribedAt: time.Now()}} {
		if _, err := targets.SubscribeTarget(ctx, sub); err != nil {
			t.Fatal(err)
		}
	}
	followers, err := targets.FollowersForMatch(ctx, saved.ID)
	if err != nil || len(followers) != 2 {
		t.Fatalf("team/player subscriptions lost after adoption: %+v %v", followers, err)
	}

}

func TestBlockedDMQueueIsDiscardedAndUnblockAllowsNewMessages(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	outbox := pg.NewOutbox(pool)
	id := common.UserID{Value: 709}

	enqueue := func(payload string) {
		t.Helper()
		if _, err := outbox.Enqueue(ctx, "MINIAPP_ACCESS", "709", "telegram.miniapp-access-request", payload); err != nil {
			t.Fatal(err)
		}
	}
	setReachable := func(reachable bool) {
		t.Helper()
		if err := chats.SetDMReachable(ctx, id, reachable); err != nil {
			t.Fatal(err)
		}
	}
	assertPending := func(count int) {
		t.Helper()
		pending, err := outbox.Pending(ctx, 10)
		if err != nil || len(pending) != count {
			t.Fatalf("want %d pending messages, got %+v: %v", count, pending, err)
		}
	}

	setReachable(true)
	enqueue(`{"chatId":709,"userId":42}`)
	enqueue(`{"userId":709}`)
	enqueue(`{"user_id":709}`)
	enqueue(`{"chatId":710,"userId":709}`)
	setReachable(false)
	setReachable(true)
	assertPending(1)

	setReachable(false)
	enqueue(`{"userId":709}`)
	assertPending(1)
	dead, err := outbox.DeadLetters(ctx)
	if err != nil || len(dead) != 0 {
		t.Fatalf("dead letters after block: %+v %v", dead, err)
	}
	setReachable(true)
	blocked, err := chats.DMUnavailable(ctx, id)
	if err != nil || blocked {
		t.Fatalf("unblock marker: %v %v", blocked, err)
	}
	enqueue(`{"userId":709}`)
	assertPending(2)
}

func TestRankingTeamAdoptionRejectsAmbiguousNames(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	if _, err := pool.Exec(ctx, `INSERT INTO data_provider(code,display_name) VALUES('RANKING_CATALOG','Ranking catalog') ON CONFLICT(code) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	for _, externalID := range []string{"catalog-a", "catalog-b"} {
		if _, err := pool.Exec(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT $1,g.id,p.id,$2,'  Duplicate Team  ' FROM game g CROSS JOIN data_provider p
 WHERE g.code='CS2' AND p.code='RANKING_CATALOG'`, common.NewTeamID().Value, externalID); err != nil {
			t.Fatal(err)
		}
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "ambiguous", ExternalID: "ambiguous", Provider: "PANDASCORE", Status: competition.EventUpcoming}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	teamID := common.NewTeamID()
	m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "ambiguous", Format: format, Status: competition.MatchNotStarted, FirstTeam: &competition.Team{ID: teamID, Name: "duplicate team", ExternalID: "ambiguous-team"}}
	saved, err := catalog.SaveMatch(ctx, m)
	if err != nil || saved.FirstTeam == nil || saved.FirstTeam.ID != teamID {
		t.Fatalf("ambiguous team adopted: %+v, %v", saved.FirstTeam, err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM team t JOIN data_provider p ON p.id=t.provider_id WHERE p.code='RANKING_CATALOG' AND t.external_id IN ('catalog-a','catalog-b')`).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatalf("catalog changed: %d, %v", remaining, err)
	}
}
