//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
	"testing"
	"time"
)

func TestRankingMovementKeepsDistinctMeasurementsPerSource(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	repo := pg.NewEnrichmentRepository(pool)
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Rank Cup", ExternalID: "rank-event", Provider: "PANDASCORE", Status: competition.EventUpcoming}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	team := competition.Team{ID: common.NewTeamID(), Name: "Rank team", ExternalID: "rank-team"}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	if _, err := catalog.SaveMatch(ctx, competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "rank-match", FirstTeam: &team, Format: format, Status: competition.MatchNotStarted}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	rank := func(value int) *int { return &value }
	cases := []struct {
		day            int
		rank, previous *int
		want           *int
	}{
		{0, rank(8), nil, rank(8)}, {0, rank(8), nil, rank(8)},
		{1, rank(5), rank(8), rank(5)}, {1, rank(5), rank(8), rank(5)},
		{1, rank(6), rank(8), rank(6)}, {0, rank(1), rank(8), rank(6)},
		{2, rank(9), rank(6), rank(9)}, {3, rank(9), rank(9), rank(9)},
		{4, nil, rank(9), nil}, {5, rank(2), nil, rank(2)},
	}
	for _, source := range []enrichment.Source{enrichment.SourceHLTV, enrichment.SourceValveVRS} {
		for _, tc := range cases {
			if err := repo.SaveRanking(ctx, enrichment.TeamRanking{TeamID: team.ID, Source: source, PublishedAt: now.AddDate(0, 0, tc.day), GlobalRank: tc.rank, Roster: []string{string(source) + now.AddDate(0, 0, tc.day).Format("2006-01-02")}}); err != nil {
				t.Fatal(err)
			}
			got, err := repo.FindRanking(ctx, team.ID, source)
			if err != nil {
				t.Fatal(err)
			}
			assertRankPointer(t, got.GlobalRank, tc.want)
			assertRankPointer(t, got.PreviousGlobalRank, tc.previous)
			if len(got.Roster) != 1 || got.Roster[0] != string(source)+got.PublishedAt.Format("2006-01-02") {
				t.Fatalf("ranking and roster must share a measurement: %+v", got)
			}
			batch, err := repo.FindRankings(ctx, []common.TeamID{team.ID}, source)
			if err != nil {
				t.Fatal(err)
			}
			assertRankPointer(t, batch[team.ID].PreviousGlobalRank, tc.previous)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := repo.SaveRanking(pg.WithTx(ctx, tx), enrichment.TeamRanking{TeamID: team.ID, Source: enrichment.SourceValveVRS, PublishedAt: now.AddDate(0, 0, 6), GlobalRank: rank(1)}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	restored, err := repo.FindRanking(ctx, team.ID, enrichment.SourceValveVRS)
	if err != nil {
		t.Fatal(err)
	}
	assertRankPointer(t, restored.GlobalRank, rank(2))
}
func assertRankPointer(t *testing.T, got, want *int) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("rank=%d, want absent", *got)
		}
		return
	}
	if got == nil || *got != *want {
		t.Fatalf("rank=%v, want %d", got, *want)
	}
}
