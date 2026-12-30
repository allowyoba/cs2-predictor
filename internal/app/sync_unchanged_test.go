package app

import (
	"context"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type finalSnapshotCatalog struct {
	*fakeSyncCatalog
	pendingSettlementStore
	saves  int
	queued []bool
}

func (c *finalSnapshotCatalog) SaveMatch(ctx context.Context, match competition.Match) (competition.Match, error) {
	c.saves++
	return c.fakeSyncCatalog.SaveMatch(ctx, match)
}

func (c *finalSnapshotCatalog) QueueMatchSettlement(_ context.Context, _ common.MatchID, resultChanged bool) error {
	c.queued = append(c.queued, resultChanged)
	return nil
}

func TestSaveMatchSnapshotReusesOnlyUnchangedFinal(t *testing.T) {
	now := time.Now()
	previous := competition.Match{
		ID: common.NewMatchID(), EventID: common.NewEventID(), Status: competition.MatchFinished, FinishedAt: &now,
		PollScheduleObservedAt: &now, Score: &competition.MatchScore{First: 2, Second: 1},
		FirstTeam: &competition.Team{ID: common.NewTeamID(), Name: "A", Location: "DE", HLTVLogoURL: "cached-crest"},
	}
	for _, tc := range []struct {
		name      string
		change    func(*competition.Match)
		wantSaves int
		wantDirty bool
	}{
		{name: "unchanged", change: func(*competition.Match) {}},
		{name: "corrected result", change: func(m *competition.Match) { m.Score = &competition.MatchScore{First: 1, Second: 2} }, wantSaves: 1, wantDirty: true},
		{name: "new stream", change: func(m *competition.Match) { m.Streams = []competition.Stream{{URL: "https://example.com/stream"}} }, wantSaves: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			incoming := previous
			first := *previous.FirstTeam
			first.Location, first.HLTVLogoURL = "", ""
			incoming.FirstTeam = &first
			incoming.FinishedAt, incoming.PollScheduleObservedAt = nil, nil
			tc.change(&incoming)
			catalog := &finalSnapshotCatalog{fakeSyncCatalog: newFakeSyncCatalog()}
			syncer := &CompetitionSynchronization{Catalog: catalog}
			got, err := syncer.saveMatchSnapshot(context.Background(), &previous, incoming)
			if err != nil {
				t.Fatal(err)
			}
			if catalog.saves != tc.wantSaves || len(catalog.queued) != 1 || catalog.queued[0] != tc.wantDirty {
				t.Fatalf("saves=%d queued=%v; want saves=%d dirty=%v", catalog.saves, catalog.queued, tc.wantSaves, tc.wantDirty)
			}
			if tc.wantSaves == 0 && (got.FirstTeam.HLTVLogoURL != "cached-crest" || got.PollScheduleObservedAt == nil || got.FinishedAt == nil) {
				t.Fatalf("cached metadata was lost: %+v", got)
			}
		})
	}
}

func TestIncompleteFinalCannotEraseEarlierResult(t *testing.T) {
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	previous := competition.Match{
		ID: common.NewMatchID(), EventID: common.NewEventID(), ExternalID: "fixture", Status: competition.MatchFinished,
		FirstTeam: &competition.Team{ID: common.NewTeamID()}, SecondTeam: &competition.Team{ID: common.NewTeamID()},
		Format: format, Score: &competition.MatchScore{First: 2, Second: 1}, Maps: []competition.MapScore{{Position: 1, First: 13, Second: 6}},
	}
	for _, tc := range []struct {
		name   string
		change func(*competition.Match)
		keep   bool
	}{
		{"score omitted", func(*competition.Match) {}, true},
		{"changed opponents", func(m *competition.Match) { m.SecondTeam = &competition.Team{ID: common.NewTeamID()} }, false},
		{"changed format", func(m *competition.Match) { m.Format.Size = 5 }, false},
		{"other match", func(m *competition.Match) { m.ID = common.NewMatchID() }, false},
		{"new event", func(m *competition.Match) { m.EventID = common.NewEventID() }, false},
		{"resumed", func(m *competition.Match) { m.Status = competition.MatchRunning }, false},
		{"forfeit", func(m *competition.Match) { m.Status = competition.MatchForfeit }, false},
		{"cancelled", func(m *competition.Match) { m.Status = competition.MatchCancelled }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			incoming := previous
			incoming.Score = nil
			incoming.Maps = nil
			tc.change(&incoming)
			catalog := &finalSnapshotCatalog{fakeSyncCatalog: newFakeSyncCatalog()}
			syncer := &CompetitionSynchronization{Catalog: catalog}
			got, err := syncer.saveMatchSnapshot(t.Context(), &previous, incoming)
			if err != nil {
				t.Fatal(err)
			}
			if tc.keep {
				if got.Score == nil || *got.Score != *previous.Score || len(got.Maps) != 1 || catalog.saves != 0 || len(catalog.queued) != 1 || catalog.queued[0] {
					t.Fatal("incomplete response replaced confirmed score")
				}
			} else if got.Score != nil || len(got.Maps) != 0 || catalog.saves != 1 || len(catalog.queued) != 0 {
				t.Fatal("reused score outside its original context")
			}
		})
	}
}
