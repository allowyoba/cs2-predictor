//go:build integration

package postgres_test

import (
	"os"
	"strings"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

func TestNIPRankingMigrationPreservesRankingAndIdentity(t *testing.T) {
	pool, ctx := newTestPool(t)
	rankings := pg.NewEnrichmentRepository(pool)
	identity := enrichment.TeamIdentity{Name: "Ninjas in Pyjamas"}
	donor, err := rankings.ImportRankedTeam(ctx, enrichment.SourceValveVRS, identity)
	if err != nil {
		t.Fatal(err)
	}
	target := common.NewTeamID()
	if _, err := pool.Exec(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
		SELECT $1,g.id,p.id,'3218','NIP' FROM game g CROSS JOIN data_provider p WHERE g.code=$2 AND p.code='PANDASCORE'`, target.Value, competition.GameCS2); err != nil {
		t.Fatal(err)
	}
	rank, points := 14, 1570
	if err := rankings.SaveIdentity(ctx, donor, enrichment.SourceValveVRS, "ninjas in pyjamas", identity.Name, enrichment.ConfidenceExactName); err != nil {
		t.Fatal(err)
	}
	if err := rankings.SaveRanking(ctx, enrichment.TeamRanking{
		TeamID: donor, Source: enrichment.SourceValveVRS, GlobalRank: &rank, Points: &points,
		PublishedAt: time.Now().UTC(), Roster: []string{"test-player"},
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("migrations/0102_link_nip_rankings.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(string(raw), "-- +goose Down")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	got, err := rankings.FindRanking(ctx, target, enrichment.SourceValveVRS)
	if err != nil || got == nil || got.Points == nil || *got.Points != points ||
		got.GlobalRank == nil || *got.GlobalRank != rank || len(got.Roster) != 1 || got.Roster[0] != "test-player" {
		t.Fatalf("ranking not transferred: %+v, %v", got, err)
	}
	linked, err := rankings.FindTeamByExternalID(ctx, enrichment.SourceValveVRS, "ninjas in pyjamas")
	if err != nil || linked == nil || *linked != target {
		t.Fatalf("identity not transferred: %v, %v", linked, err)
	}
	if old, err := rankings.FindRanking(ctx, donor, enrichment.SourceValveVRS); err != nil || old != nil {
		t.Fatalf("duplicate ranking remains: %+v, %v", old, err)
	}
}

func TestCS2RankingReconciliationPreservesAmbiguousIdentities(t *testing.T) {
	pool, ctx := newTestPool(t)
	rankings := pg.NewEnrichmentRepository(pool)
	insertTeam := func(externalID string) common.TeamID {
		t.Helper()
		id := common.NewTeamID()
		if _, err := pool.Exec(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
			SELECT $1,g.id,p.id,$2,$2 FROM game g CROSS JOIN data_provider p
			WHERE g.code='CS2' AND p.code='PANDASCORE'`, id.Value, externalID); err != nil {
			t.Fatal(err)
		}
		return id
	}
	donor, target := insertTeam("133719"), insertTeam("139565")
	for _, externalID := range []string{"confirmed-by-team-only", "also-used-by-donor"} {
		if err := rankings.SaveIdentity(ctx, donor, enrichment.SourceValveVRS, externalID, externalID, enrichment.ConfidenceExactName); err != nil {
			t.Fatal(err)
		}
	}
	if err := rankings.SaveIdentity(ctx, donor, enrichment.SourceHLTV, "single-identity", "single identity", enrichment.ConfidenceExactName); err != nil {
		t.Fatal(err)
	}
	for i, source := range []enrichment.Source{enrichment.SourceHLTV, enrichment.SourceValveVRS} {
		rank := 20 + i
		if err := rankings.SaveRanking(ctx, enrichment.TeamRanking{
			TeamID: donor, Source: source, GlobalRank: &rank, PublishedAt: time.Now().UTC(), Roster: []string{"player"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile("migrations/0103_reconcile_cs2_rankings.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(string(raw), "-- +goose Down")
	for range 2 {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, up); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		source     enrichment.Source
		externalID string
		want       common.TeamID
	}{
		{enrichment.SourceHLTV, "single-identity", target},
		{enrichment.SourceValveVRS, "confirmed-by-team-only", donor},
		{enrichment.SourceValveVRS, "also-used-by-donor", donor},
	} {
		got, err := rankings.FindTeamByExternalID(ctx, item.source, item.externalID)
		if err != nil || got == nil || *got != item.want {
			t.Fatalf("identity %s = %v, %v; want %v", item.externalID, got, err, item.want)
		}
	}
	got, err := rankings.FindRanking(ctx, target, enrichment.SourceHLTV)
	if err != nil || got == nil || len(got.Roster) != 1 || got.Roster[0] != "player" {
		t.Fatalf("singleton ranking was not moved with its roster: %+v, %v", got, err)
	}
	got, err = rankings.FindRanking(ctx, donor, enrichment.SourceValveVRS)
	if err != nil || got == nil {
		t.Fatalf("ambiguous donor lost its ranking: %+v, %v", got, err)
	}
}
