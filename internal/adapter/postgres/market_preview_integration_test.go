//go:build integration

package postgres_test

import (
	"context"
	"cybersport-predictor/internal/domain/oddsmodel"
	"strings"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func TestMarketPreviewOnlyForOptedInActiveAudience(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(4 * time.Hour)
	m.ScheduledAt = &start
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	id := common.ChatID{Value: -883}
	previews := pg.NewMarketPreviews(pool, "book")
	scoring := pg.NewOddsRepository(pool)
	scoring.Bookmaker = "internal:test"
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	subs := pg.NewSubscriptionRepository(pool)
	if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: id, EventID: m.EventID, SubscribedAt: now, Active: true}); err != nil {
		t.Fatal(err)
	}
	checkLocks := func(want bool) {
		t.Helper()
		for _, name := range []string{"cs2predictor:market-previews", "shadow-catalog:PROPLINE", "shadow-catalog:MOVIODDS", "shadow-catalog:ODDSLINK"} {
			held, err := pg.NewScheduledLock(pool).Execute(ctx, name, func(context.Context) error { return nil })
			if err != nil || held != want {
				t.Fatalf("%s held=%t err=%v", name, held, err)
			}
		}
	}
	work := func(n, expectedTargets int) {
		t.Helper()
		targets, err := previews.ShadowTargets(ctx, now, "PROPLINE")
		if err != nil || len(targets) != expectedTargets || expectedTargets == 1 && (targets[0].ID != m.ID || targets[0].Game != "cs2") {
			t.Fatalf("shadow targets %d want %d: %v", len(targets), expectedTargets, err)
		}
		if expectedTargets == 1 {
			if err := previews.RecordShadowCatalog(ctx, "PROPLINE", targets[0], now, "candidate"); err != nil {
				t.Fatal(err)
			}
		}
		jobs, err := previews.OddsWork(ctx, now)
		if err != nil || len(jobs) != n || n == 1 && jobs[0].MatchID != m.ID {
			t.Fatalf("work %d want %d: %v", len(jobs), n, err)
		}
	}
	toggle := func(k common.ChatNotificationKind, v bool) {
		t.Helper()
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(k), v); err != nil {
			t.Fatal(err)
		}
	}
	work(0, 0)
	checkLocks(false)
	toggle(common.ChatMarketOdds, true)
	checkLocks(true)
	work(0, 0)
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	work(1, 1)
	if _, err := pool.Exec(ctx, "UPDATE event_subscription SET poll_match_ids=ARRAY[gen_random_uuid()],poll_until=$1 WHERE chat_id=$2", start, id.Value); err != nil {
		t.Fatal(err)
	}
	work(0, 0)
	if _, err := pool.Exec(ctx, "UPDATE event_subscription SET poll_match_ids=ARRAY[$1::uuid] WHERE chat_id=$2", m.ID.Value, id.Value); err != nil {
		t.Fatal(err)
	}
	work(1, 1)
	targets, err := previews.ShadowTargets(ctx, now, "ODDSLINK")
	if err != nil || len(targets) != 1 || !targets[0].Observed.IsZero() {
		t.Fatal("provider isolation", err)
	}
	targets[0].Lines = []oddsmodel.WinnerLine{{EventID: "first"}}
	if err := previews.RecordShadowCatalog(ctx, "ODDSLINK", targets[0], now, "candidate"); err != nil {
		t.Fatal(err)
	}
	restarted := pg.NewMarketPreviews(pool, "book")
	targets, err = restarted.ShadowTargets(ctx, now.Add(time.Minute), "ODDSLINK")
	if err != nil || len(targets) != 1 || !targets[0].Observed.Equal(now) || len(targets[0].Lines) != 1 || targets[0].Lines[0].EventID != "first" {
		t.Fatal("lost sampling state", err)
	}
	toggle(common.ChatMarketOdds, false)
	work(0, 0)
	checkLocks(false)
	toggle(common.ChatMarketOdds, true)
	checkLocks(true)
	toggle(common.ChatMarketLate, true)

	quote := &prediction.OddsSnapshot{ObservedAt: now, FixtureID: "fixture", Bookmaker: scoring.Bookmaker, FormatKind: m.Format.Kind, FormatSize: m.Format.Size, Prices: map[string]int{"2:0": 250, "2:1": 350, "0:2": 450, "1:2": 550}}
	if err := scoring.RecordOddsSearch(ctx, m, 2, quote, now); err != nil {
		t.Fatal(err)
	}
	if q, err := previews.QuoteForMatch(ctx, m); err != nil || q != nil {
		t.Fatal("internal quote leaked")
	}
	polls := pg.NewPredictionRepository(pool)
	service := prediction.NewService(polls, &oddsTestGateway{}, common.FixedClock(now))
	poll, _, err := service.Ensure(ctx, m, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q, err := previews.FreezePreview(ctx, poll, m, true); err != nil || q != nil {
		t.Fatalf("missing preview: %v", err)
	}
	work(1, 1)
	quote.Bookmaker = "book"
	if err := previews.RecordOddsSearch(ctx, m, 2, quote, now); err != nil {
		t.Fatal(err)
	}
	work(0, 1)
	if q, err := scoring.QuoteForMatch(ctx, m); err != nil || q == nil || !q.IsInternal() {
		t.Fatal("preview replaced scoring cache")
	}
	count := func(want int) {
		t.Helper()
		if err := previews.QueueMarketPreviews(ctx, now); err != nil {
			t.Fatal(err)
		}
		var got int
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM outbox_event WHERE event_type='telegram.poll-odds' AND payload->>'market'='true'").Scan(&got); err != nil || got != want {
			t.Fatalf("got %d notices want %d %v", got, want, err)
		}
	}
	toggle(common.ChatMarketLate, false)
	count(0)
	toggle(common.ChatMarketLate, true)
	for _, offset := range []time.Duration{-31 * time.Minute, time.Minute} {
		quote.ObservedAt = now.Add(offset)
		if err := previews.RecordOddsSearch(ctx, m, 2, quote, now); err != nil {
			t.Fatal(err)
		}
		if q, err := previews.QuoteForMatch(ctx, m); err != nil || q != nil {
			t.Fatal("invalid observation accepted")
		}
		count(0)
	}
	quote.ObservedAt = now
	if err := previews.RecordOddsSearch(ctx, m, 2, quote, now); err != nil {
		t.Fatal(err)
	}
	count(1)
	if q, err := previews.PendingMarketNotice(ctx, poll.ID, now.Add(31*time.Minute)); err != nil || q != nil {
		t.Fatal("expired notice")
	}
	count(1)
	if q, err := previews.PendingMarketNotice(ctx, poll.ID, now); err != nil || q == nil {
		t.Fatalf("late quote unavailable: %v", err)
	}
	toggle(common.ChatMarketOdds, false)
	if q, err := previews.PendingMarketNotice(ctx, poll.ID, now); err != nil || q != nil {
		t.Fatal("late market notice after opt-out")
	}
	toggle(common.ChatMarketOdds, true)
	if err := previews.MarkMarketPreview(ctx, poll.ID, 42); err != nil {
		t.Fatal(err)
	}
	quote.Prices["2:0"] = 800
	if err := previews.RecordOddsSearch(ctx, m, 3, quote, now); err != nil {
		t.Fatal(err)
	}
	q, sent, err := previews.MarketPreview(ctx, poll.ID)
	if err != nil || q == nil || q.Prices["2:0"] != 250 || sent == nil || *sent != 42 {
		t.Fatalf("preview changed: %v", err)
	}
	if p, err := polls.FindPoll(ctx, poll.ID); err != nil || p == nil || p.Odds != nil || p.OddsMode != "" {
		t.Fatal("preview changed the contest")
	}
	vote := prediction.Vote{PollID: poll.ID, UserID: common.UserID{Value: 44}, DisplayName: "Player", OptionIndex: 0, VotedAt: now}
	if err := polls.SaveVote(ctx, vote); err != nil {
		t.Fatal(err)
	}
	toggle(common.ChatModelOdds, true)
	if _, err := scoring.SaveInternalOddsSnapshot(ctx, poll.ID, oddsmodel.Snapshot{Probabilities: map[string]float64{"2:0": 0.5, "2:1": 0.2, "0:2": 0.1, "1:2": 0.2}}); err != nil {
		t.Fatal(err)
	}
	active := pg.NewScoringRepository(pool)
	labels := func(market, model string) {
		t.Helper()
		rows, err := active.ActivePredictions(ctx, vote.UserID, 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("reading active previews: %d %v", len(rows), err)
		}
		if (market == "" && rows[0].MarketPrices != "") || !strings.Contains(rows[0].MarketPrices, market) || !strings.Contains(rows[0].ModelPrices, model) {
			t.Fatal("incorrect prices or ordering")
		}
		preview := rows[0].PollPrices
		if len(preview.Rows) != 4 || preview.Rows[0].Score != "2:0" || preview.Rows[0].Model != strings.TrimPrefix(model, "2:0 ") ||
			preview.Rows[0].Market != strings.TrimPrefix(market, "2:0 ") || (preview.Source != "") != (market != "") {
			t.Fatal("comparison rows did not follow the displayed order and settings")
		}
	}
	labels("2:0 2.50", "2:0 2.00")
	toggle(common.ChatMarketOdds, false)
	labels("", "2:0 2.00")
	toggle(common.ChatMarketOdds, true)
	m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	labels("2:0 4.50", "2:0 10.00")
	if q, err := previews.QuoteForMatch(ctx, m); err != nil || q != nil {
		t.Fatal("stale team order")
	}
}

func TestScoringAndPreviewAttemptBucketsAreIndependent(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	at := time.Now().UTC().Truncate(15 * time.Minute)
	for _, store := range []*pg.OddsRepository{pg.NewMarketPreviews(pool, "test"), pg.NewOddsRepository(pool)} {
		for _, reason := range []string{"quote_found", "quota_exhausted", "provider_deferred"} {
			for range 2 {
				if err := store.RecordOddsAttempt(ctx, m.ID, 4, reason, at); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	var scoring, market, throttled int
	err := pool.QueryRow(ctx, `SELECT sum(attempts) FILTER(WHERE reason='scoring:quote_found'),sum(attempts) FILTER(WHERE reason='market:quote_found'),sum(attempts) FILTER(WHERE reason NOT LIKE '%:quote_found') FROM match_odds_attempt WHERE match_id=$1`, m.ID.Value).Scan(&scoring, &market, &throttled)
	if err != nil || scoring != 2 || market != 2 || throttled != 4 {
		t.Fatal(scoring, market, throttled, err)
	}
}
