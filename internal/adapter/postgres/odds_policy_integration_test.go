//go:build integration

package postgres_test

import (
	"context"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/shadow"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"log/slog"
	"testing"
	"time"
)

type oddsTestClock struct{ now time.Time }

func (c *oddsTestClock) Now() time.Time { return c.now }

type oddsTestProvider struct {
	calls int
	quote *prediction.OddsSnapshot
}

func (p *oddsTestProvider) MatchOdds(context.Context, competition.Match, competition.GameCode) (*prediction.OddsSnapshot, error) {
	p.calls++
	return p.quote, nil
}

func (p *oddsTestProvider) MatchOddsBatch(ctx context.Context, matches []competition.Match, game competition.GameCode) (map[common.MatchID]*prediction.OddsSnapshot, error) {
	out := map[common.MatchID]*prediction.OddsSnapshot{}
	for _, m := range matches {
		q, err := p.MatchOdds(ctx, m, game)
		if err != nil {
			return out, err
		}
		out[m.ID] = q
	}
	return out, nil
}

type oddsTestGateway struct{ sent int }

func (g *oddsTestGateway) Send(_ context.Context, p prediction.Poll) (prediction.SentPoll, error) {
	g.sent++
	return prediction.SentPoll{PollID: p.ID.Value.String(), MessageID: int64(g.sent)}, nil
}
func (g *oddsTestGateway) Close(context.Context, prediction.Poll) error  { return nil }
func (g *oddsTestGateway) Cancel(context.Context, prediction.Poll) error { return nil }

func TestOddsPoliciesLifecycleAndIndependentVotes(t *testing.T) {
	pool, ctx := newTestPool(t)
	odds := pg.NewOddsRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	clock := &oddsTestClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	start := clock.now.Add(2 * time.Hour)
	event := competition.Event{ID: common.NewEventID(), ExternalID: "odds-policies", Provider: "PANDASCORE", Game: competition.GameCS2, Name: "Policies", Status: competition.EventUpcoming}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "policy-match", Format: format, Status: competition.MatchNotStarted, ScheduledAt: &start, FirstTeam: &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "pol-a"}, SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "pol-b"}}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	q := &prediction.OddsSnapshot{ObservedAt: clock.now, FixtureID: "fixture", Bookmaker: "book", FormatKind: format.Kind, FormatSize: format.Size, Prices: map[string]int{"2:0": 250, "2:1": 350, "0:2": 450, "1:2": 550}}
	gateway := &oddsTestGateway{}
	service := prediction.NewService(polls, gateway, clock)
	service.Odds = &app.OddsPreparation{Settings: odds, Clock: clock}
	modes := []prediction.OddsMode{prediction.OddsInfo, prediction.OddsWait, prediction.OddsLate, prediction.OddsSeparate}
	saved := map[prediction.OddsMode]prediction.Poll{}
	for i, mode := range modes {
		id := common.ChatID{Value: int64(-9100 - i)}
		if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, Timezone: "UTC"}); err != nil {
			t.Fatal(err)
		}
		policy, err := odds.OddsPolicy(ctx, id)
		if err != nil || policy.Mode != prediction.OddsInfo || policy.Rankings != "BOTH" {
			t.Fatalf("default: %+v %v", policy, err)
		}
		policy.Enabled = true
		policy.Mode = mode
		if err := odds.SetOddsPolicy(ctx, id, policy); err != nil {
			t.Fatal(err)
		}
		if mode == prediction.OddsWait {
			local := app.OddsPreparation{Settings: odds, Clock: clock, Catalog: catalog, Local: app.NewInternalOdds(&ratingFixture{OddsRepository: odds, m: m}, clock)}
			ready, err := local.PreparePolicy(ctx, m, id)
			if err != nil || !ready.Final || ready.Defer || !ready.Snapshot.IsInternal() || !ready.Snapshot.Matches(m.Format) {
				t.Fatalf("cold local quote: %+v %v", ready, err)
			}
			later := start.Add(5 * time.Hour)
			copyMatch := m
			copyMatch.ScheduledAt = &later
			plan, err := service.Odds.(prediction.OddsPolicyPreparer).PreparePolicy(ctx, copyMatch, id)
			if err != nil || !plan.Defer {
				t.Fatalf("wait did not defer: %+v %v", plan, err)
			}
		}
		p, _, err := service.Ensure(ctx, m, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		saved[mode] = p
	}
	provider := &oddsTestProvider{quote: q}
	lifecycle := &app.OddsLifecycle{Store: odds, Catalog: catalog, Provider: provider, Clock: clock, Lock: pg.NewClusterLock(pool), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if work, err := odds.OddsWork(ctx, clock.now); err != nil {
		t.Fatal(err)
	} else if len(work) != 1 {
		t.Fatalf("work %+v", work)
	}
	lifecycle.Dispatch(ctx)
	lifecycle.Dispatch(ctx)
	if provider.calls != 1 {
		t.Fatalf("shared refresh calls=%d", provider.calls)
	}
	separate := saved[prediction.OddsSeparate]
	active, err := odds.ActiveOddsContests(ctx, separate.ChatID)
	if err != nil || len(active) != 1 || active[0].ID != separate.ID {
		t.Fatal("scoped contest", err)
	}
	allActive, err := odds.ActiveOddsContestsAll(ctx)
	if err != nil || len(allActive) != 1 || allActive[0].ID != separate.ID {
		t.Fatal("all contests", err)
	}
	for _, change := range []string{
		"DELETE FROM poll_option WHERE poll_id=$1 AND option_index=3",
		"UPDATE esport_match SET actual_started_at=now()-interval '1 minute' WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)",
		"UPDATE match_poll SET first_team_id=second_team_id,second_team_id=first_team_id WHERE id=$1",
		"UPDATE telegram_chat SET active=false WHERE id=(SELECT chat_id FROM match_poll WHERE id=$1)",
	} {
		t.Run("unavailable contest", func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err = tx.Exec(ctx, change, separate.ID.Value); err != nil {
				t.Fatal(err)
			}
			scoped := pg.WithTx(ctx, tx)
			if got, err := odds.ActiveOddsContests(scoped, separate.ChatID); err != nil || len(got) != 0 {
				t.Error("unavailable chat contest", err)
			}
			if got, err := odds.ActiveOddsContestsAll(scoped); err != nil || len(got) != 0 {
				t.Error("unavailable global contest", err)
			}
		})
	}
	for _, mode := range []prediction.OddsMode{prediction.OddsInfo, prediction.OddsSeparate} {
		p, err := polls.FindPoll(ctx, saved[mode].ID)
		if err != nil || p.Odds == nil {
			t.Fatalf("late quote missing for %s: %+v %v", mode, p, err)
		}
	}
	p, err := polls.FindPoll(ctx, saved[prediction.OddsLate].ID)
	if err != nil || p.Odds != nil {
		t.Fatalf("late policy locked early: %+v %v", p, err)
	}
	clock.now = start.Add(-59 * time.Minute)
	q.ObservedAt = clock.now
	lifecycle.Dispatch(ctx)
	lifecycle.Dispatch(ctx)
	if provider.calls != 2 {
		t.Fatalf("late lock did not refresh once: %d", provider.calls)
	}
	p, err = polls.FindPoll(ctx, p.ID)
	if err != nil || p.Odds == nil {
		t.Fatalf("late lock failed: %+v %v", p, err)
	}
	var notices int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE event_type='telegram.poll-odds'`).Scan(&notices); err != nil || notices != 3 {
		t.Fatalf("notices %d %v", notices, err)
	}
	// A changed policy must not change an already published poll.
	policy := prediction.DefaultOddsPolicy()
	policy.Enabled = true
	policy.Mode = prediction.OddsWait
	policy.Rankings = "SINGLE"
	policy.Primary = "ODDS"
	if err := odds.SetOddsPolicy(ctx, p.ChatID, policy); err != nil {
		t.Fatal(err)
	}
	unchanged, _, err := service.Ensure(ctx, m, p.ChatID, nil)
	if err != nil || unchanged.OddsMode != prediction.OddsLate {
		t.Fatalf("policy was rewritten: %+v %v", unchanged, err)
	}
	// Separate contest predictions are independent of native poll votes.
	v := prediction.Vote{PollID: separate.ID, UserID: common.UserID{Value: 99001}, DisplayName: "Player", OptionIndex: 0, VotedAt: clock.now}
	if err := odds.SaveOddsVote(ctx, common.ChatID{Value: -999}, v); err == nil {
		t.Fatal("cross-chat vote accepted")
	}
	t.Run("authorized callback survives lease loss and storage failure", func(t *testing.T) {
		dedup := pg.NewUpdateDeduplicator(pool)
		first, err := dedup.Begin(ctx, 99, &v.VotedAt)
		if err != nil {
			t.Fatal(err)
		}
		if err = dedup.Finish(ctx, 99, first.Token, false); err != nil {
			t.Fatal(err)
		}
		retryAt := start.Add(time.Minute)
		next, err := dedup.Begin(ctx, 99, &retryAt)
		if err != nil {
			t.Fatal(err)
		}
		if err = odds.EnqueueOddsVote(ctx, 1, 99, first.Token, separate.ChatID, v); err == nil {
			t.Fatal("stale worker authorized")
		}
		if err = odds.EnqueueOddsVote(ctx, 1, 99, next.Token, separate.ChatID, v); err != nil {
			t.Fatal(err)
		}
		if replay, err := dedup.Begin(ctx, 99, &retryAt); err != nil || !replay.Completed {
			t.Fatal("receipt missing", err)
		}
		if _, err = pool.Exec(ctx, "ALTER TABLE odds_prediction_vote ADD CONSTRAINT fail_inbox CHECK(user_id<>99001)"); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = pool.Exec(ctx, "ALTER TABLE odds_prediction_vote DROP CONSTRAINT IF EXISTS fail_inbox") }()
		if err = odds.ApplyOddsVote(ctx, 1, 99); err == nil {
			t.Fatal("storage failure ignored")
		}
		if _, err = pool.Exec(ctx, "ALTER TABLE odds_prediction_vote DROP CONSTRAINT fail_inbox; UPDATE telegram_odds_vote_inbox SET retry_at=now()"); err != nil {
			t.Fatal(err)
		}
		if _, err = pg.NewRetentionRepository(pool).DeleteProcessedUpdatesBefore(ctx, retryAt); err != nil {
			t.Fatal(err)
		}
		if replay, err := dedup.Begin(ctx, 99, &retryAt); err != nil || !replay.Completed {
			t.Fatal("pending receipt expired", err)
		}
		done := make(chan error, 2)
		for range 2 {
			go func() { done <- pg.NewOddsRepository(pool).RecoverOddsVotes(ctx, 1) }()
		}
		for range 2 {
			if err = <-done; err != nil {
				t.Fatal(err)
			}
		}
		var at time.Time
		var pending int
		if err = pool.QueryRow(ctx, `SELECT voted_at,(SELECT count(*) FROM telegram_odds_vote_inbox) FROM odds_prediction_vote WHERE poll_id=$1`, v.PollID.Value).Scan(&at, &pending); err != nil || pending != 0 || !at.Equal(v.VotedAt) {
			t.Fatal("original choice not restored", err)
		}
	})
	t.Run("equal timestamps follow update order even after archival", func(t *testing.T) {
		dedup := pg.NewUpdateDeduplicator(pool)
		apply := func(id int64, option int, stale bool) {
			t.Helper()
			choice := v
			choice.OptionIndex = option
			if stale {
				choice.DisplayName = "Outdated"
			}
			receipt, err := dedup.Begin(ctx, id, &choice.VotedAt)
			if err != nil {
				t.Fatal(err)
			}
			if err = odds.EnqueueOddsVote(ctx, 1, id, receipt.Token, separate.ChatID, choice); err != nil {
				t.Fatal(err)
			}
			err = odds.ApplyOddsVote(ctx, 1, id)
			if stale && !errors.Is(err, prediction.ErrOddsVoteSuperseded) || !stale && err != nil {
				t.Fatalf("unexpected replay outcome %v", err)
			}
		}
		apply(101, 1, false)
		apply(100, 2, true)
		apply(103, 0, false)
		next := v
		next.VotedAt = next.VotedAt.Add(2 * time.Minute)
		next.OptionIndex = 1
		if err := odds.SaveOddsVote(ctx, separate.ChatID, next); err != nil {
			t.Fatal(err)
		}
		checkArchived := func(want int) {
			t.Helper()
			var option int
			if err := pool.QueryRow(ctx, "SELECT option_index FROM odds_vote_revision WHERE poll_id=$1 AND user_id=$2 AND voted_at=$3", v.PollID.Value, v.UserID.Value, v.VotedAt).Scan(&option); err != nil || option != want {
				t.Fatal("wrong archived choice", err)
			}
		}
		apply(102, 2, true)
		checkArchived(0)
		apply(104, 1, true)
		checkArchived(1)
		apply(105, 0, true)
		checkArchived(0)
		var name string
		if err := pool.QueryRow(ctx, "SELECT display_name FROM telegram_user WHERE id=$1", v.UserID.Value).Scan(&name); err != nil || name != v.DisplayName {
			t.Fatal("stale replay changed profile", err)
		}
	})
	if votes, err := polls.Votes(ctx, separate.ID); err != nil || len(votes) != 0 {
		t.Fatalf("separate vote changed native poll: %v %v", votes, err)
	}
	later := v
	later.OptionIndex, later.VotedAt = 1, v.VotedAt.Add(2*time.Minute)
	for range 2 {
		if err := odds.SaveOddsVote(ctx, separate.ChatID, later); err != nil {
			t.Fatal(err)
		}
	}
	delayed := v
	delayed.OptionIndex, delayed.VotedAt = 2, v.VotedAt.Add(time.Minute)
	if err := odds.SaveOddsVote(ctx, separate.ChatID, delayed); !errors.Is(err, prediction.ErrOddsVoteSuperseded) {
		t.Fatalf("delayed: %v", err)
	}
	m.ActualStartedAt = &delayed.VotedAt
	// Info quotes must never create odds stakes, even with standard votes.
	info := saved[prediction.OddsInfo]
	v.PollID = info.ID
	if err := polls.SaveVote(ctx, v); err != nil {
		t.Fatal(err)
	}
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	// The separate prediction may differ from any standard prediction.
	for _, poll := range []prediction.Poll{separate, info} {
		if err := pg.NewSettlementRepository(pool).MarkSettled(ctx, poll.ID, scoring.SettlementResult{Hash: "2:0"}, clock.now); err != nil {
			t.Fatal(err)
		}
	}
	months, err := odds.AvailableOddsMonths(ctx, separate.ChatID, false)
	if err != nil || len(months) != 1 {
		t.Fatalf("independent months: %v %v", months, err)
	}
	events, err := odds.AvailableOddsEventIDs(ctx, separate.ChatID, false)
	if err != nil || len(events) != 1 || events[0] != event.ID {
		t.Fatalf("independent events: %v %v", events, err)
	}
	rows, err := odds.OddsLeaderboard(ctx, separate.ChatID, event.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("independent ranking: %+v %v", rows, err)
	}
	want := q.Prices[separate.Options[0].Score.String()]*10 - 1000
	if separate.Options[0].Score.First != 2 || separate.Options[0].Score.Second != 0 {
		want = -1000
	}
	if rows[0].Points != want {
		t.Fatalf("profit=%d want=%d", rows[0].Points, want)
	}
	stats, err := pg.NewScoringRepository(pool).UserChatStatsForPeriod(ctx, v.UserID, scoring.ForEvent(event.ID).ForChat(&separate.ChatID))
	if err != nil || len(stats) != 1 || stats[0].Predictions != 0 || stats[0].OddsStakes != 1 || int(stats[0].OddsProfit) != want {
		t.Fatalf("separate stats %+v %v", stats, err)
	}
	for _, test := range []struct {
		at    time.Time
		index int
	}{{v.VotedAt, -1}, {later.VotedAt, 2}, {start, 1}} {
		if _, err := pool.Exec(ctx, "UPDATE esport_match SET actual_started_at=$2 WHERE id=$1", m.ID.Value, test.at); err != nil {
			t.Fatal(err)
		}
		if test.index >= 0 {
			score := separate.Options[test.index].Score
			if _, err := pool.Exec(ctx, "UPDATE esport_match SET first_score=$2,second_score=$3 WHERE id=$1", m.ID.Value, score.First, score.Second); err != nil {
				t.Fatal(err)
			}
		}
		got, err := odds.OddsLeaderboard(ctx, separate.ChatID, event.ID)
		if err != nil {
			t.Fatal(err)
		}
		if test.index < 0 {
			if len(got) != 0 {
				t.Fatal("late votes counted")
			}
			if ids, err := odds.AvailableOddsEventIDs(ctx, separate.ChatID, false); err != nil || len(ids) != 0 {
				t.Fatal("late event", err)
			}
			if months, err := odds.AvailableOddsMonths(ctx, separate.ChatID, false); err != nil || len(months) != 0 {
				t.Fatal("late month", err)
			}
			continue
		}
		var idx int
		if err := pool.QueryRow(ctx, "SELECT option_index FROM odds_prediction_vote WHERE poll_id=$1 AND user_id=$2", separate.ID.Value, v.UserID.Value).Scan(&idx); err != nil || idx != 1 {
			t.Fatal("latest vote overwritten", err)
		}
		if len(got) != 1 || got[0].Points != q.Prices[separate.Options[test.index].Score.String()]*10-1000 {
			t.Fatalf("choice %d: %+v", test.index, got)
		}
	}
	m.ActualStartedAt = nil
	rows, err = odds.OddsLeaderboard(ctx, info.ChatID, event.ID)
	if err != nil || len(rows) != 0 {
		t.Fatalf("informational quote scored: %+v %v", rows, err)
	}
	v.PollID = separate.ID
	v.VotedAt = start.Add(time.Minute)
	if err := odds.SaveOddsVote(ctx, separate.ChatID, v); err == nil {
		t.Fatal("late vote accepted")
	}
	// Quotes cannot survive a schedule or team correction.
	shifted := start.Add(time.Hour)
	m.ScheduledAt = &shifted
	cached, err := odds.QuoteForMatch(ctx, m)
	if err != nil || cached != nil {
		t.Fatalf("stale quote reused: %+v %v", cached, err)
	}

	// Waiting polls publish as soon as a shared quote is ready, without waiting for match sync.
	waitID := saved[prediction.OddsWait].ChatID
	if _, err := pool.Exec(ctx, `INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) VALUES($1,$2,now(),true)`, waitID.Value, event.ID.Value); err != nil {
		t.Fatal(err)
	}
	nextStart := clock.now.Add(5 * time.Hour)
	next := m
	next.ID = common.NewMatchID()
	next.ExternalID = "wait-ready"
	next.Status = competition.MatchNotStarted
	next.Score = nil
	next.ScheduledAt = &nextStart
	if _, err := catalog.SaveMatch(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, waitID, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	publication := app.MatchPublication{Predictions: service, Eve: &app.EventEveScheduler{Catalog: catalog, Clock: clock, Lock: lifecycle.Lock, Log: lifecycle.Log}}
	before := gateway.sent
	lifecycle.Dispatch(ctx)
	publication.Reconcile(ctx)
	lifecycle.Dispatch(ctx)
	publication.Reconcile(ctx)
	ready, err := polls.FindByMatchAndChat(ctx, next.ID, waitID)
	if err != nil || ready == nil || ready.Odds == nil || gateway.sent != before+1 {
		t.Fatalf("wait publication: %+v %v sent=%d", ready, err, gateway.sent)
	}
	// Missing markets are checked once per window, across repeated dispatches.
	missing := next
	missing.ID = common.NewMatchID()
	missing.ExternalID = "missing-market"
	provider.quote = nil
	if _, err := catalog.SaveMatch(ctx, missing); err != nil {
		t.Fatal(err)
	}
	infoPoll, _, err := service.Ensure(ctx, missing, info.ChatID, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := provider.calls
	lifecycle.Dispatch(ctx)
	lifecycle.Dispatch(ctx)
	if provider.calls != calls+1 {
		t.Fatalf("negative cache calls=%d", provider.calls-calls)
	}
	clock.now = nextStart.Add(-2 * time.Hour)
	lifecycle.Dispatch(ctx)
	lifecycle.Dispatch(ctx)
	if provider.calls != calls+2 {
		t.Fatalf("window calls=%d", provider.calls-calls)
	}
	clock.now = nextStart.Add(-50 * time.Minute)
	lifecycle.Dispatch(ctx)
	lifecycle.Dispatch(ctx)
	state, _, err := odds.OddsNoticeState(ctx, infoPoll.ID)
	if err != nil || state != "FALLBACK" {
		t.Fatalf("missing market fallback=%s %v", state, err)
	}
	var duplicates int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE event_type='telegram.poll-odds' AND aggregate_id=$1`, infoPoll.ID.Value.String()).Scan(&duplicates); err != nil || duplicates != 0 {
		t.Fatalf("fallback notices=%d %v", duplicates, err)
	}

}

func TestAlreadyPublishedOddsAllowOneFinalMarketRefresh(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	repository := pg.NewOddsRepository(pool)
	start := *match.ScheduledAt
	early := start.Add(-2 * time.Hour)
	quote := &prediction.OddsSnapshot{
		FixtureID: "early", Bookmaker: "book", ObservedAt: early,
		FormatKind: match.Format.Kind, FormatSize: match.Format.Size,
		Prices: map[string]int{"2:0": 250, "2:1": 350, "0:2": 450, "1:2": 550},
	}
	poll := prediction.Poll{
		ID: common.NewPollID(), MatchID: match.ID, ChatID: common.ChatID{Value: -883},
		ClosesAt: start, Status: prediction.PollOpen, OddsMode: prediction.OddsInfo, Odds: quote, OddsFinal: true,
	}
	for i, score := range match.Format.PossibleScores() {
		poll.Options = append(poll.Options, prediction.Option{Index: i, Score: score})
	}
	if _, err := pg.NewPredictionRepository(pool).SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	if err := repository.RecordOddsSearch(ctx, match, 3, quote, early); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		minutes int
		count   int
	}{{36, 0}, {35, 1}, {15, 0}} {
		work, err := repository.OddsWork(ctx, start.Add(-time.Duration(check.minutes)*time.Minute))
		if err != nil || len(work) != check.count {
			t.Fatalf("T-%d: work=%+v err=%v", check.minutes, work, err)
		}
	}
	if err := repository.RecordOddsSearch(ctx, match, 4, nil, start.Add(-35*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if work, err := repository.OddsWork(ctx, start.Add(-34*time.Minute)); err != nil || len(work) != 0 {
		t.Fatalf("final refresh repeated: %+v %v", work, err)
	}
	if current, err := repository.QuoteForMatch(ctx, match); err != nil || current == nil || current.FixtureID != quote.FixtureID {
		t.Fatalf("early quote lost after failed refresh: %+v %v", current, err)
	}
	if locked, err := repository.QuoteForLock(ctx, match); err != nil || locked != nil {
		t.Fatalf("old quote reused for a late lock: %+v %v", locked, err)
	}
}

func TestInternalOddsCutoverPreservesFrozenProviderPoll(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	clock := &oddsTestClock{now: time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)}
	start := clock.now.Add(2 * time.Hour)
	match.ScheduledAt = &start
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		past := match
		past.ID = common.NewMatchID()
		past.ExternalID = past.ID.Value.String()
		pastStart := start.AddDate(0, 0, -i)
		pastEnd := pastStart.Add(time.Hour)
		past.ScheduledAt, past.FinishedAt = &pastStart, &pastEnd
		past.Status = competition.MatchFinished
		past.Score = &competition.MatchScore{First: 2, Second: 1}
		if _, err := catalog.SaveMatch(ctx, past); err != nil {
			t.Fatal(err)
		}
	}

	legacy := pg.NewOddsRepository(pool)
	legacy.Bookmaker = "legacy"
	quote := &prediction.OddsSnapshot{FixtureID: "old", Bookmaker: legacy.Bookmaker, ObservedAt: clock.now,
		FormatKind: match.Format.Kind, FormatSize: match.Format.Size,
		Prices: map[string]int{"2:0": 250, "2:1": 350, "0:2": 450, "1:2": 550}}
	if err := legacy.RecordOddsSearch(ctx, match, 3, quote, clock.now); err != nil {
		t.Fatal(err)
	}
	polls := pg.NewPredictionRepository(pool)
	service := prediction.NewService(polls, &oddsTestGateway{}, clock)
	service.Odds = &app.OddsPreparation{Settings: legacy, Clock: clock}
	policy := prediction.DefaultOddsPolicy()
	policy.Enabled, policy.Mode = true, prediction.OddsWait
	frozenChat := common.ChatID{Value: -883}
	if err := legacy.SetOddsPolicy(ctx, frozenChat, policy); err != nil {
		t.Fatal(err)
	}
	frozen, _, err := service.Ensure(ctx, match, frozenChat, nil)
	if err != nil || frozen.Odds == nil {
		t.Fatalf("legacy poll: %+v %v", frozen, err)
	}

	own := pg.NewOddsRepository(pool)
	own.Bookmaker = app.InternalOddsSource
	service.Odds = &app.OddsPreparation{Settings: own, Clock: clock}
	activeChat := common.ChatID{Value: -884}
	if _, err := pg.NewChatRepository(pool).Save(ctx, chat.Settings{ChatID: activeChat, Active: true, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	policy.Mode = prediction.OddsLate
	if err := own.SetOddsPolicy(ctx, activeChat, policy); err != nil {
		t.Fatal(err)
	}
	waiting, _, err := service.Ensure(ctx, match, activeChat, nil)
	if err != nil || waiting.Odds != nil {
		t.Fatalf("late poll published odds early: %+v %v", waiting, err)
	}
	lifecycle := &app.OddsLifecycle{Provider: app.NewInternalOdds(own, clock), Store: own, Catalog: catalog, Clock: clock,
		Lock: pg.NewClusterLock(pool), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	lifecycle.Dispatch(ctx)
	if locked, err := own.QuoteForLock(ctx, match); err != nil || locked != nil {
		t.Fatalf("pre-lock quote accepted: %+v %v", locked, err)
	}
	clock.now = start.Add(-59 * time.Minute)
	lifecycle.Dispatch(ctx)
	ready, err := polls.FindPoll(ctx, waiting.ID)
	if err != nil || ready == nil || !ready.Odds.IsInternal() || !ready.Odds.Matches(match.Format) ||
		ready.Odds.TrainedBefore == nil || !ready.Odds.TrainedBefore.Equal(clock.now.Truncate(time.Hour)) {
		t.Fatalf("missing internal snapshot after lock: %+v %v", ready, err)
	}
	old, err := polls.FindPoll(ctx, frozen.ID)
	if err != nil || old == nil || old.Odds == nil || old.Odds.Bookmaker != legacy.Bookmaker || old.Odds.Prices["2:0"] != 250 {
		t.Fatalf("frozen price changed: %+v %v", old, err)
	}
	var archive int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM match_market_quote_history WHERE match_id=$1", match.ID.Value).Scan(&archive); err != nil || archive != 1 {
		t.Fatalf("external benchmark history contaminated: %d %v", archive, err)
	}
}

type ratingFixture struct {
	*pg.OddsRepository
	m competition.Match
}

func (r *ratingFixture) OddsModelHistory(_ context.Context, _ competition.GameCode, _, cutoff time.Time, _ bool) ([]oddsmodel.Match, error) {
	var rows []oddsmodel.Match
	for i := range 10 {
		end := cutoff.Add(-time.Duration(i+1) * 24 * time.Hour)
		rows = append(rows, oddsmodel.Match{ID: common.NewMatchID(), First: r.m.FirstTeam.ID, Second: r.m.SecondTeam.ID, StartedAt: end.Add(-time.Hour), AvailableAt: end, Format: r.m.Format, Final: competition.MatchScore{First: 2, Second: 1}})
	}
	return rows, nil
}

type failedOddsGateway struct{ oddsTestGateway }

func (*failedOddsGateway) Send(context.Context, prediction.Poll) (prediction.SentPoll, error) {
	return prediction.SentPoll{}, io.ErrUnexpectedEOF
}

func TestInstantPublication(t *testing.T) {
	pool, ctx := newTestPool(t)
	odds := pg.NewOddsRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	clock := &oddsTestClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	start := clock.now.Add(2 * time.Hour)
	event := competition.Event{ID: common.NewEventID(), ExternalID: "odds-policies", Provider: "PANDASCORE", Game: competition.GameCS2, Name: "Policies", Status: competition.EventUpcoming}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "policy-match", Format: format, Status: competition.MatchNotStarted, ScheduledAt: &start, FirstTeam: &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "pol-a"}, SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "pol-b"}}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}

	odds.Bookmaker = app.InternalOddsSource
	id := common.ChatID{Value: -9201}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	policy := prediction.DefaultOddsPolicy()
	policy.Enabled = true
	policy.Mode = prediction.OddsInstant
	if err := odds.SetOddsPolicy(ctx, id, policy); err != nil {
		t.Fatal(err)
	}
	gateway := &oddsTestGateway{}
	service := prediction.NewService(polls, gateway, clock)
	service.Odds = &app.OddsPreparation{Settings: odds, Clock: clock, Catalog: catalog, Local: app.NewInternalOdds(&ratingFixture{OddsRepository: odds, m: m}, clock)}
	failed := prediction.NewService(polls, &failedOddsGateway{}, clock)
	failed.Odds = service.Odds
	if _, _, err := failed.Ensure(ctx, m, id, nil); err == nil {
		t.Fatal("failed delivery accepted")
	}
	draft, err := polls.FindByMatchAndChat(ctx, m.ID, id)
	if err != nil || draft == nil || draft.Odds != nil || draft.TelegramPollID != nil {
		t.Fatalf("invalid draft after rollback: %v", err)
	}
	clock.now = clock.now.Add(time.Minute)
	posted, _, err := service.Ensure(ctx, m, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := clock.now
	clock.now = clock.now.Add(time.Minute)
	if _, _, err := service.Ensure(ctx, m, id, nil); err != nil {
		t.Fatal(err)
	}
	p, err := polls.FindPoll(ctx, posted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gateway.sent != 1 || p.OddsMode != prediction.OddsInstant || p.Odds == nil || !p.Odds.IsInternal() || !p.Odds.Matches(format) || !p.Odds.ObservedAt.Equal(first) {
		t.Fatalf("sent %d mode %s quote %+v", gateway.sent, p.OddsMode, p.Odds)
	}
	var frozen bool
	if err := pool.QueryRow(ctx, `SELECT s.recorded_at<=p.published_at FROM match_poll p
 JOIN poll_internal_odds_snapshot s ON s.poll_id=p.id WHERE p.id=$1`, p.ID.Value).Scan(&frozen); err != nil || !frozen {
		t.Fatal("model was not frozen by publication", err)
	}
	target := shadow.Target{ID: m.ID, A: m.FirstTeam.ID, B: m.SecondTeam.ID, Start: start, Kind: string(format.Kind), Size: format.Size}
	published := first.Add(time.Second)
	line := oddsmodel.WinnerLine{EventID: "fixture", Provider: "ODDSLINK", Bookmaker: "test", Market: "h2h", UpdatedAt: first, ReceivedAt: first, First: 2, Second: 2}
	target.Lines = []oddsmodel.WinnerLine{line}
	if err := odds.RecordShadowCatalog(ctx, "ODDSLINK", target, first, "matched"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET status='CLOSED',published_at=$2 WHERE id=$1", p.ID.Value, published); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET status='FINISHED',first_score=2,second_score=0,actual_started_at=scheduled_at WHERE id=$1", m.ID.Value); err != nil {
		t.Fatal(err)
	}
	if err := pg.NewSettlementRepository(pool).MarkSettled(ctx, p.ID, scoring.SettlementResult{Hash: "2:0"}, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: 99002}, DisplayName: "Player", OptionIndex: 1, VotedAt: published.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	checkBalance := func(n int) {
		t.Helper()
		got, err := odds.OddsLeaderboard(ctx, id, event.ID)
		if err != nil || len(got) != n || (n == 1 && got[0].Points != -1000) {
			t.Fatalf("instant: %+v %v", got, err)
		}
	}
	if games, err := catalog.RecentChatResults(ctx, id); err != nil || len(games) != 1 || games[0].ID != m.ID {
		t.Fatalf("settled results %d %v", len(games), err)
	}
	if games, err := catalog.RecentChatResults(ctx, common.ChatID{Value: -99122}); err != nil || len(games) != 0 {
		t.Fatal("cross-group results", err)
	}
	checkBalance(1)
	for _, at := range []time.Time{published, start} {
		if _, err := pool.Exec(ctx, "UPDATE esport_match SET actual_started_at=$2 WHERE id=$1", m.ID.Value, at); err != nil {
			t.Fatal(err)
		}
		if at.Equal(published) {
			checkBalance(0)
		} else {
			checkBalance(1)
		}
	}
	report, err := odds.ShadowQuality(ctx, first, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	prefix := "CS2/" + oddsmodel.Version + "/"
	pub, late := report[prefix+"publication"], report[prefix+"T-15"]
	if pub == nil || pub.Paired != 1 || late == nil || late.Paired != 0 || late.Eligible != 1 {
		t.Fatalf("invalid paired windows %+v %+v", pub, late)
	}
	checkExcluded := func(reason string) {
		t.Helper()
		report, err := odds.ShadowQuality(ctx, first, start.Add(time.Hour))
		if err != nil || len(report) != 0 {
			t.Errorf("%s retained in shadow comparison: %v", reason, err)
		}
	}
	setRecorded := func(at any) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE poll_internal_odds_snapshot SET recorded_at=$2 WHERE poll_id=$1", p.ID.Value, at); err != nil {
			t.Fatal(err)
		}
	}
	setRecorded(published.Add(time.Microsecond))
	checkExcluded("late model")
	setRecorded(nil)
	checkExcluded("undated model")
	setRecorded(published)
	if report, err := odds.ShadowQuality(ctx, first, start.Add(time.Hour)); err != nil || len(report) != 2 {
		t.Fatal("model recorded at publication rejected", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET scheduled_at=scheduled_at+interval '10 minutes' WHERE id=$1", m.ID.Value); err != nil {
		t.Fatal(err)
	}
	checkExcluded("old schedule")
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET scheduled_at=$2 WHERE id=$1", m.ID.Value, start); err != nil {
		t.Fatal(err)
	}
	if report, err := odds.ShadowQuality(ctx, first, start.Add(time.Hour)); err != nil || len(report) != 2 {
		t.Fatal("restored schedule rejected", err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM poll_option WHERE poll_id=$1 AND option_index=0", p.ID.Value); err != nil {
		t.Fatal(err)
	}
	checkBalance(0)
	if ids, err := odds.AvailableOddsEventIDs(ctx, id, false); err != nil || len(ids) != 0 {
		t.Fatal("incomplete event", err)
	}
	if months, err := odds.AvailableOddsMonths(ctx, id, false); err != nil || len(months) != 0 {
		t.Fatal("incomplete month", err)
	}
	checkExcluded("incomplete line")

}

func TestDualStandingsCorrectResultWithoutChargingMissingOutcome(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	clock := &oddsTestClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	start := clock.now.Add(time.Hour)
	m.ScheduledAt = &start
	m.Maps = nil
	catalog := pg.NewCompetitionRepository(pool)
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	event, err := catalog.FindEvent(ctx, m.EventID)
	if err != nil || event == nil {
		t.Fatal("missing event")
	}
	id := common.ChatID{Value: -883}
	policy, mode, err := prediction.OddsPreset("dual")
	if err != nil || mode == nil || policy.Rankings != "BOTH" {
		t.Fatal("missing dual preset")
	}
	chats := pg.NewChatRepository(pool)
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, PointsMode: *mode, Active: true, Locale: common.LocaleEN, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	odds := pg.NewOddsRepository(pool)
	odds.Bookmaker = app.InternalOddsSource
	if err := odds.SetOddsPolicy(ctx, id, policy); err != nil {
		t.Fatal(err)
	}
	polls := pg.NewPredictionRepository(pool)
	gateway := &oddsTestGateway{}
	svc := prediction.NewService(polls, gateway, clock)
	svc.Odds = &app.OddsPreparation{Settings: odds, Clock: clock, Catalog: catalog, Local: app.NewInternalOdds(&ratingFixture{OddsRepository: odds, m: m}, clock)}
	p, _, err := svc.Ensure(ctx, m, id, nil)
	if err != nil || p.Odds == nil || p.PointsMode != competition.PointsSeries {
		t.Fatal("missing frozen series line", err)
	}
	user := common.UserID{Value: 42}
	vote := prediction.Vote{PollID: p.ID, UserID: user, DisplayName: "Player", OptionIndex: 0, VotedAt: start.Add(-time.Minute)}
	if err := polls.SaveVote(ctx, vote); err != nil {
		t.Fatal(err)
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", p.ID.Value)
	clock.now = start.Add(time.Hour)
	scores := pg.NewScoringRepository(pool)
	tx := func(ctx context.Context, work func(context.Context) error) error { return pg.RunInTx(ctx, pool, work) }
	settlement := app.NewResultSettlementService(polls, scores, pg.NewSettlementRepository(pool), scoring.NewService(polls, scores, clock), pg.NewOutbox(pool), clock, tx)
	m.Status = competition.MatchFinished
	m.ActualStartedAt = &start
	check := func(revision, first, second, points, profit int) {
		t.Helper()
		m.Score = &competition.MatchScore{First: first, Second: second}
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
		for _, expected := range []int{1, 0} {
			if n, err := settlement.Settle(ctx, *event, m); err != nil || n != expected {
				t.Fatalf("revision %d handled=%d want=%d err=%v", revision, n, expected, err)
			}
		}
		board, err := scores.Leaderboard(ctx, id, scoring.ForEvent(event.ID))
		if err != nil || len(board) != 1 || board[0].Points != points || board[0].Predictions != 1 {
			t.Fatalf("revision %d points: %+v %v", revision, board, err)
		}
		priced, err := odds.OddsLeaderboard(ctx, id, event.ID)
		if err != nil || len(priced) != 1 || priced[0].Points != profit || priced[0].Predictions != 1 {
			t.Fatalf("revision %d profit: %+v %v", revision, priced, err)
		}
		all, err := scores.UserBets(ctx, user, &id, 10)
		if err != nil {
			t.Fatal(err)
		}
		page, _, err := scores.UserBetsPage(ctx, user, &id, "", "", 10, nil)
		if err != nil {
			t.Fatal(err)
		}
		byEvent, err := scores.UserBetsForEvent(ctx, user, id, event.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, bets := range [][]scoring.UserBet{all, page, byEvent} {
			if len(bets) != 1 || bets[0].SettlementPending || bets[0].Points != points || bets[0].Recalculated != (revision > 1) || bets[0].Odds == nil || bets[0].Odds.Pick != "2:0" || bets[0].Odds.ProfitMilli != profit {
				t.Fatalf("history mismatch at revision %d", revision)
			}
		}
		var rev, pending int
		if err := pool.QueryRow(ctx, `SELECT revision,(SELECT count(*) FROM outbox_event WHERE aggregate_id=$2 AND event_type='telegram.match-result' AND discarded_at IS NULL) FROM match_settlement WHERE poll_id=$1`, p.ID.Value, p.ID.Value.String()).Scan(&rev, &pending); err != nil || rev != revision || pending != 1 || gateway.sent != 1 {
			t.Fatalf("revision=%d pending=%d sent=%d err=%v", rev, pending, gateway.sent, err)
		}
	}
	price := p.Odds.Prices["2:0"]
	check(1, 2, 0, 3, price*10-1000)
	check(2, 2, 1, 1, -1000)
	check(3, 0, 2, 0, -1000)
	check(4, 2, 0, 3, price*10-1000)
	for _, mode := range []prediction.OddsMode{prediction.OddsWait, prediction.OddsLate, prediction.OddsInstant} {
		t.Run(string(mode), func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err = tx.Exec(ctx, "UPDATE poll_odds_policy SET mode=$2 WHERE poll_id=$1", p.ID.Value, mode); err != nil {
				t.Fatal(err)
			}
			scoped := pg.WithTx(ctx, tx)
			if board, err := odds.OddsLeaderboard(scoped, id, event.ID); err != nil || len(board) != 1 {
				t.Fatal("complete line missing", err)
			}
			if _, err = tx.Exec(ctx, "DELETE FROM poll_option WHERE poll_id=$1 AND option_index=3", p.ID.Value); err != nil {
				t.Fatal(err)
			}
			if board, err := odds.OddsLeaderboard(scoped, id, event.ID); err != nil || len(board) != 0 {
				t.Fatal("missing outcome charged", err)
			}
			if history, err := scores.UserBets(scoped, user, &id, 10); err != nil || len(history) != 1 || history[0].Odds != nil || history[0].Points != 3 {
				t.Fatal("incorrect history for incomplete line", err)
			}
		})
	}
	run("UPDATE poll_option SET first_score=5 WHERE poll_id=$1 AND option_index=1", p.ID.Value)
	if board, err := odds.OddsLeaderboard(ctx, id, event.ID); err != nil || len(board) != 0 {
		t.Fatal("invalid series line counted", err)
	}
	if bets, err := scores.UserBets(ctx, user, &id, 10); err != nil || len(bets) != 1 || bets[0].Odds != nil {
		t.Fatal("invalid line in history", err)
	}
	if board, err := scores.Leaderboard(ctx, id, scoring.ForEvent(event.ID)); err != nil || len(board) != 1 || board[0].Points != 3 {
		t.Fatal("standard points changed", err)
	}
}

func TestClosedContestReplaysOnlyAuthorizedPreStartReceipts(t *testing.T) {
	pool, ctx, p, kickoff := closedOddsFixture(t)
	odds := pg.NewOddsRepository(pool)
	dedup := pg.NewUpdateDeduplicator(pool)
	v := prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: 42}, DisplayName: "Player", OptionIndex: 0, VotedAt: kickoff.Add(-time.Second)}
	if err := odds.SaveOddsVote(ctx, p.ChatID, v); !errors.Is(err, prediction.ErrOddsContestClosed) {
		t.Fatal("direct post-close write accepted", err)
	}
	for i, at := range []time.Time{v.VotedAt, kickoff, kickoff.Add(time.Second)} {
		seq := int64(100 + i)
		claim, err := dedup.Begin(ctx, seq, &at)
		if err != nil {
			t.Fatal(err)
		}
		v.OptionIndex = i
		if err := odds.EnqueueOddsVote(ctx, 1, seq, claim.Token, p.ChatID, v); err != nil {
			t.Fatal(err)
		}
		assertPollDeliveryState(t, ctx, pool, "early_vote_overdue", 1)
		err = odds.ApplyOddsVote(ctx, 1, seq)
		if i == 0 && err != nil || i > 0 && !errors.Is(err, prediction.ErrOddsContestClosed) {
			t.Fatalf("cutoff %d: %v", i, err)
		}
		assertPollDeliveryState(t, ctx, pool, "early_vote_overdue", 0)
	}
	var option, native int
	if err := pool.QueryRow(ctx, `SELECT option_index,(SELECT count(*) FROM prediction_vote) FROM odds_prediction_vote WHERE poll_id=$1`, p.ID.Value).Scan(&option, &native); err != nil || option != 0 || native != 0 {
		t.Fatal("incorrect replay or native vote mutation", err)
	}
}

func closedOddsFixture(t *testing.T) (*pgxpool.Pool, context.Context, prediction.Poll, time.Time) {
	t.Helper()
	pool, ctx, m := normalizationFixture(t)
	polls := pg.NewPredictionRepository(pool)
	kickoff := time.Now().UTC().Truncate(time.Microsecond).Add(-10 * time.Minute)
	m.ActualStartedAt = &kickoff
	m.Score = &competition.MatchScore{First: 2}
	m.Status = competition.MatchFinished
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	q := &prediction.OddsSnapshot{ObservedAt: kickoff.Add(-time.Hour), FixtureID: "fixture", Bookmaker: "test", FormatKind: m.Format.Kind, FormatSize: m.Format.Size, Prices: map[string]int{"2:0": 250, "2:1": 350, "0:2": 450, "1:2": 550}}
	p := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -883}, MatchID: m.ID, FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, OddsMode: prediction.OddsSeparate, Odds: q, OddsFinal: true, ClosesAt: *m.ScheduledAt, BotManagedDeadline: true, Status: prediction.PollClosed}
	for i, s := range m.Format.PossibleScores() {
		p.Options = append(p.Options, prediction.Option{Index: i, Score: s})
	}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	return pool, ctx, p, kickoff
}

func TestSeparateBO2NeedsDrawEvenWhenPickingWinner(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start := now.Add(time.Hour)
	m.Format = competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}
	m.ScheduledAt, m.Maps = &start, nil
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	odds := pg.NewOddsRepository(pool)
	p := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -883}, MatchID: m.ID,
		FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, OddsMode: prediction.OddsSeparate, OddsFinal: true,
		ClosesAt: start, Status: prediction.PollOpen, Odds: &prediction.OddsSnapshot{ObservedAt: now, FixtureID: "fixture", Bookmaker: "test",
			FormatKind: m.Format.Kind, FormatSize: 2, Prices: map[string]int{"2:0": 260, "1:1": 300, "0:2": 350}}}
	for i, s := range m.Format.PossibleScores() {
		p.Options = append(p.Options, prediction.Option{Index: i, Score: s})
	}
	if _, err := pg.NewPredictionRepository(pool).SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	vote := prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: 80}, DisplayName: "Player", OptionIndex: 0, VotedAt: now}
	if err := odds.SaveOddsVote(ctx, p.ChatID, vote); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM poll_option WHERE poll_id=$1 AND first_score=1 AND second_score=1", p.ID.Value); err != nil {
		t.Fatal(err)
	}
	if active, err := odds.ActiveOddsContests(ctx, p.ChatID); err != nil || len(active) != 0 {
		t.Fatal("draw missing from active contest", err)
	}
	vote.OptionIndex = 2
	vote.VotedAt = now.Add(time.Second)
	if err := odds.SaveOddsVote(ctx, p.ChatID, vote); !errors.Is(err, prediction.ErrOddsContestClosed) {
		t.Fatal("unpriced draw allowed vote change", err)
	}
	var index int
	if err := pool.QueryRow(ctx, "SELECT option_index FROM odds_prediction_vote WHERE poll_id=$1 AND user_id=$2", p.ID.Value, vote.UserID.Value).Scan(&index); err != nil || index != 0 {
		t.Fatal("prior selection lost", err)
	}
}
