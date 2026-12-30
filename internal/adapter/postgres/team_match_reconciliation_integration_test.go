//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

func TestRankingRefreshReconcilesOnlyUnambiguousMappedRequests(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewEnrichmentRepository(pool)
	for _, tc := range []struct {
		name       string
		provider   string
		mapped     bool
		ambiguous  bool
		otherFeed  bool
		stale      bool
		status     enrichment.TeamMatchStatus
		wantStatus enrichment.TeamMatchStatus
	}{
		{name: "mapped", mapped: true, wantStatus: enrichment.TeamMatchConfirmed},
		{name: "missing identity", wantStatus: enrichment.TeamMatchPending},
		{name: "ambiguous owners", mapped: true, ambiguous: true, wantStatus: enrichment.TeamMatchPending},
		{name: "ranking only", provider: "RANKING_CATALOG", mapped: true, wantStatus: enrichment.TeamMatchPending},
		{name: "other source", mapped: true, otherFeed: true, wantStatus: enrichment.TeamMatchPending},
		{name: "older feed", mapped: true, stale: true, wantStatus: enrichment.TeamMatchPending},
		{name: "rejected", mapped: true, status: enrichment.TeamMatchRejected, wantStatus: enrichment.TeamMatchRejected},
		{name: "confirmed", mapped: true, status: enrichment.TeamMatchConfirmed, wantStatus: enrichment.TeamMatchConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			team := common.NewTeamID()
			name := team.Value.String()
			provider := tc.provider
			if provider == "" {
				provider = "PANDASCORE"
			}
			if _, err := pool.Exec(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
				SELECT $1,g.id,p.id,$2,$2 FROM game g CROSS JOIN data_provider p
				WHERE g.code='CS2' AND p.code=$3`, team.Value, name, provider); err != nil {
				t.Fatal(err)
			}
			source := enrichment.SourceValveVRS
			if tc.mapped {
				if err := repo.SaveIdentity(ctx, team, source, name, "  "+name+"  ", enrichment.ConfidenceExactName); err != nil {
					t.Fatal(err)
				}
			}
			if tc.ambiguous {
				other, err := repo.ImportRankedTeam(ctx, source, enrichment.TeamIdentity{Name: "Other " + name})
				if err != nil {
					t.Fatal(err)
				}
				if err := repo.SaveIdentity(ctx, other, source, "other-"+name, name, enrichment.ConfidenceManual); err != nil {
					t.Fatal(err)
				}
			}
			ranking := enrichment.TeamRanking{TeamID: team, Source: source, PublishedAt: time.Now().UTC(), Roster: []string{"player"}}
			if tc.stale {
				if err := repo.SaveRanking(ctx, ranking); err != nil {
					t.Fatal(err)
				}
				ranking.PublishedAt = ranking.PublishedAt.Add(-time.Hour)
			}
			requestSource := source
			if tc.otherFeed {
				requestSource = enrichment.SourceHLTV
			}
			status := tc.status
			if status == "" {
				status = enrichment.TeamMatchPending
			}
			request := enrichment.TeamMatchRequest{ID: common.NewRequestID(), ExternalName: name, Source: requestSource, Status: status, CreatedAt: time.Now().UTC()}
			if err := repo.CreateRequest(ctx, request, nil); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := repo.SaveRanking(ctx, ranking); err != nil {
					t.Fatal(err)
				}
			}
			got, _, err := repo.FindRequest(ctx, request.ID)
			if err != nil || got == nil || got.Status != tc.wantStatus {
				t.Fatalf("request = %+v, %v; want %s", got, err, tc.wantStatus)
			}
			if status == enrichment.TeamMatchPending && tc.wantStatus == enrichment.TeamMatchConfirmed {
				if got.BestTeamID == nil || *got.BestTeamID != team || got.ResolvedAt == nil {
					t.Fatalf("missing resolution: %+v", got)
				}
			} else if got.ResolvedAt != nil {
				t.Fatalf("unrelated request changed: %+v", got)
			}
		})
	}
}
