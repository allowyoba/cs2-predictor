//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestOddsModelHistoryPreservesResultAvailabilityAndMarketOrientation(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	start := *match.ScheduledAt
	finish := start.Add(time.Hour)
	match.Status = competition.MatchFinished
	match.FinishedAt = &finish
	match.Score = &competition.MatchScore{First: 2, Second: 1}
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	poll := prediction.Poll{
		ID: common.NewPollID(), ChatID: common.ChatID{Value: -883}, MatchID: match.ID,
		Status: prediction.PollOpen, ClosesAt: start,
		FirstTeamID: match.SecondTeam.ID, SecondTeamID: match.FirstTeam.ID,
		Odds: &prediction.OddsSnapshot{
			FixtureID: "history", Bookmaker: "book", ObservedAt: start.Add(-time.Hour),
			FormatKind: match.Format.Kind, FormatSize: match.Format.Size,
			Prices: map[string]int{"0:2": 200, "1:2": 300, "2:1": 400, "2:0": 500},
		},
	}
	for i, score := range match.Format.PossibleScores() {
		poll.Options = append(poll.Options, prediction.Option{Index: i, Score: score})
	}
	if _, err := pg.NewPredictionRepository(pool).SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	repository := pg.NewOddsRepository(pool)
	first := oddsmodel.Snapshot{Version: "original", TrainedBefore: start, Probabilities: map[string]float64{"2:0": 0.25}}
	if _, err := repository.SaveInternalOddsSnapshot(ctx, poll.ID, first); err != nil {
		t.Fatal(err)
	}
	retry := oddsmodel.Snapshot{Version: "retry", TrainedBefore: finish, Probabilities: map[string]float64{"2:0": 0.75}}
	stored, err := repository.SaveInternalOddsSnapshot(ctx, poll.ID, retry)
	if err != nil || stored == nil || stored.Version != first.Version || stored.Probabilities["2:0"] != first.Probabilities["2:0"] {
		t.Fatalf("original model snapshot lost on retry: %+v, %v", stored, err)
	}

	for _, compareMarket := range []bool{false, true} {
		history, err := repository.OddsModelHistory(ctx, competition.GameCS2, start.Add(-time.Hour), finish.Add(time.Hour), compareMarket)
		if err != nil || len(history) != 1 {
			t.Fatalf("market=%v: history=%v err=%v", compareMarket, history, err)
		}
		result := history[0]
		if result.First != match.FirstTeam.ID || !result.AvailableAt.Truncate(time.Microsecond).Equal(finish.Truncate(time.Microsecond)) ||
			result.Final != *match.Score || len(result.Maps) != 1 || result.Maps[0].Winner != competition.OutcomeFirst {
			t.Fatalf("wrong match history: %+v", result)
		}
		if compareMarket && (len(result.MarketPrices) != 4 || result.MarketPrices["2:0"] != 200 || result.MarketPrices["2:1"] != 300) {
			t.Fatalf("market prices did not follow team order: %v", result.MarketPrices)
		}
		if !compareMarket && len(result.MarketPrices) != 0 {
			t.Fatalf("runtime history loaded market prices: %v", result.MarketPrices)
		}
	}
	for _, observedAt := range []time.Time{start.Add(-30 * time.Minute), start.Add(-5 * time.Minute)} {
		quote := &prediction.OddsSnapshot{
			FixtureID: "shared", Bookmaker: "book", ObservedAt: observedAt,
			FormatKind: match.Format.Kind, FormatSize: match.Format.Size,
			Prices: map[string]int{"0:2": 600, "1:2": 700, "2:1": 500, "2:0": 400},
		}
		if observedAt.After(start.Add(-15 * time.Minute)) {
			quote.Prices["2:0"] = 900
		}
		if err := repository.RecordOddsSearch(ctx, match, 4, quote, observedAt); err != nil {
			t.Fatal(err)
		}
	}
	history, err := repository.OddsModelHistory(ctx, competition.GameCS2, start.Add(-time.Hour), finish.Add(time.Hour), true)
	if err != nil || len(history) != 1 || history[0].MarketPrices["2:0"] != 400 || history[0].MarketObservedAt.Sub(start.Add(-30*time.Minute)).Abs() > time.Microsecond {
		t.Fatalf("expected the most recent shared price before cutoff: %+v, %v", history, err)
	}

}

func TestCorrectedParticipantsRespectTrainingCutoff(t *testing.T) {
	for name, alsoRescheduled := range map[string]bool{"team": false, "team and time": true} {
		t.Run(name, func(t *testing.T) {
			pool, ctx, m := normalizationFixture(t)
			catalog := pg.NewCompetitionRepository(pool)
			repo := pg.NewOddsRepository(pool)
			now := time.Now().UTC().Truncate(time.Second)
			start, finish, cutoff := now.Add(-4*time.Hour), now.Add(-3*time.Hour), now.Add(-time.Hour)
			m.ScheduledAt = &start
			m.FinishedAt = &finish
			m.Status = competition.MatchFinished
			m.Score = &competition.MatchScore{First: 2, Second: 1}
			save := func() {
				t.Helper()
				if _, err := catalog.SaveMatch(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			save()
			if _, err := pool.Exec(ctx, "UPDATE esport_match SET result_observed_at=$2 WHERE id=$1", m.ID.Value, finish); err != nil {
				t.Fatal(err)
			}
			history := func(at time.Time) []oddsmodel.Match {
				t.Helper()
				h, err := repo.OddsModelHistory(ctx, competition.GameCS2, start.Add(-time.Hour), at, false)
				if err != nil {
					t.Fatal(err)
				}
				return h
			}
			save()
			if len(history(cutoff)) != 1 {
				t.Fatal("unchanged replay moved the result")
			}
			m.SecondTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "replacement", Name: "Replacement"}
			if alsoRescheduled {
				later := start.Add(time.Minute)
				m.ScheduledAt = &later
			}
			save()
			if len(history(cutoff)) != 0 {
				t.Errorf("replacement leaked into prior training window, rescheduled=%t", alsoRescheduled)
			}
			h := history(now.Add(time.Hour))
			if len(h) != 1 || h[0].Second != m.SecondTeam.ID || !h[0].AvailableAt.After(cutoff) {
				t.Error("corrected result missing or incorrectly timed")
			}
		})
	}
}
