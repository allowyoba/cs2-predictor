package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type oddsBatchCatalog struct {
	competition.Catalog
	rows                    []competition.Match
	events                  map[common.EventID]competition.GameCode
	batches, singles, reads int
	fail                    bool
}

func (c *oddsBatchCatalog) FindMatchesByIDs(_ context.Context, ids []common.MatchID) ([]competition.Match, error) {
	c.batches++
	if c.fail {
		return nil, errors.New("batch failed")
	}
	return c.rows, nil
}
func (c *oddsBatchCatalog) FindMatch(_ context.Context, id common.MatchID) (*competition.Match, error) {
	c.singles++
	for i := range c.rows {
		if c.rows[i].ID == id {
			return &c.rows[i], nil
		}
	}
	return nil, nil
}
func (c *oddsBatchCatalog) FindEvent(_ context.Context, id common.EventID) (*competition.Event, error) {
	c.reads++
	return &competition.Event{ID: id, Game: c.events[id]}, nil
}

func TestOddsBatchReadsSharedEventsOnce(t *testing.T) {
	now := time.Now()
	for _, fail := range []bool{false, true} {
		cs, dota := common.NewEventID(), common.NewEventID()
		catalog := &oddsBatchCatalog{events: map[common.EventID]competition.GameCode{cs: competition.GameCS2, dota: competition.GameDota2}, fail: fail}
		service := OddsLifecycle{Catalog: catalog, Clock: common.FixedClock(now)}
		if groups, err := service.oddsGroups(context.Background(), nil); err != nil || len(groups) != 0 || catalog.batches != 0 || catalog.reads != 0 || catalog.singles != 0 {
			t.Fatal("empty schedule consumed database reads")
		}
		var work []prediction.OddsWork
		for i := range 64 {
			start := now.Add(time.Duration(90-i) * time.Minute)
			event := cs
			if i%2 == 1 {
				event = dota
			}
			m := competition.Match{ID: common.NewMatchID(), EventID: event, Status: competition.MatchNotStarted, ScheduledAt: &start, FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"}}
			work = append(work, prediction.OddsWork{MatchID: m.ID})
			catalog.rows = append(catalog.rows, m)
		}
		work = append(work, work[0], prediction.OddsWork{MatchID: common.NewMatchID()})
		groups, err := service.oddsGroups(context.Background(), work)
		expected := 0
		if fail {
			expected = 65
		}
		if err != nil || catalog.batches != 1 || catalog.singles != expected || catalog.reads != 2 {
			t.Fatal(err, catalog.batches, catalog.singles, catalog.reads)
		}
		for _, game := range competition.Games {
			rows := groups[game]
			if len(rows) != 32 {
				t.Fatal("unexpected batch size", game, len(rows))
			}
			for i, m := range rows {
				if catalog.events[m.EventID] != game || i > 0 && !rows[i-1].ScheduledAt.Before(*m.ScheduledAt) {
					t.Fatal("game or priority changed")
				}
			}
		}
	}
}

func TestOddsCandidateRejectsStartedFixture(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)
	m := competition.Match{ScheduledAt: &later, FirstTeam: &competition.Team{}, SecondTeam: &competition.Team{}, Status: competition.MatchNotStarted}
	if !oddsCandidate(&m, now) {
		t.Fatal("upcoming match excluded")
	}
	m.ActualStartedAt = &now
	if oddsCandidate(&m, now) {
		t.Fatal("actual start ignored")
	}
	m.ActualStartedAt = nil
	if oddsCandidate(&m, later) {
		t.Fatal("scheduled start ignored")
	}
}
