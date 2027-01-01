//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

func pollRankingFixture(t testing.TB, dota bool) (context.Context, *pg.EnrichmentRepository, []common.TeamID) {
	t.Helper()
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	ids := []common.TeamID{m.FirstTeam.ID, m.SecondTeam.ID}
	sources := []enrichment.Source{enrichment.SourceValveVRS, enrichment.SourceHLTV}
	roster := []string{"one", "two", "three", "four", "five"}
	if dota {
		sources = []enrichment.Source{enrichment.SourceOpenDota}
		roster = nil
		for i, id := range ids {
			ids[i] = common.NewTeamID()
			if _, err := pool.Exec(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT $1,g.id,t.provider_id,'dota-'||t.external_id,t.name FROM team t CROSS JOIN game g WHERE t.id=$2 AND g.code='DOTA2'`, ids[i].Value, id.Value); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, id := range ids {
		for _, source := range sources {
			rank := i + 1
			if err := repo.SaveRanking(ctx, enrichment.TeamRanking{TeamID: id, Source: source, GlobalRank: &rank, Roster: roster, PublishedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return ctx, repo, ids
}

func TestPollRankingBatch(t *testing.T) {
	ctx, repo, ids := pollRankingFixture(t, false)
	rows, err := repo.PollRankings(ctx, ids[0], ids[1])
	if err != nil || len(rows) != 4 {
		t.Fatalf("rows %d err %v", len(rows), err)
	}
	for i, row := range rows {
		if row.TeamID != ids[i%2] || row.Source != []enrichment.Source{enrichment.SourceValveVRS, enrichment.SourceHLTV}[i/2] || row.GlobalRank == nil || *row.GlobalRank != 1+i%2 || len(row.Roster) != 0 {
			t.Errorf("unexpected ranking at %d", i)
		}
	}
}

func BenchmarkPollRankings(b *testing.B) {
	b.Run("CS2", func(b *testing.B) { benchmarkPollReads(b, false) })
	b.Run("Dota2", func(b *testing.B) { benchmarkPollReads(b, true) })
}
func benchmarkPollReads(b *testing.B, dota bool) {
	ctx, repo, ids := pollRankingFixture(b, dota)
	for _, mode := range []string{"parallel", "serial", "batch"} {
		b.Run(mode, func(b *testing.B) {
			for b.Loop() {
				if mode == "batch" {
					if _, err := repo.PollRankings(ctx, ids[0], ids[1]); err != nil {
						b.Fatal(err)
					}
					continue
				}
				var group errgroup.Group
				if mode == "serial" {
					group.SetLimit(1)
				}
				for _, source := range []enrichment.Source{enrichment.SourceValveVRS, enrichment.SourceHLTV} {
					group.Go(func() error { _, err := repo.FindRankings(ctx, ids, source); return err })
				}
				if err := group.Wait(); err != nil {
					b.Fatal(err)
				}
				if dota {
					if _, err := repo.FindRankings(ctx, ids, enrichment.SourceOpenDota); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
