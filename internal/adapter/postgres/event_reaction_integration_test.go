//go:build integration

package postgres_test

import (
	"context"
	"cybersport-predictor/internal/app"
	"errors"
	"fmt"
	"github.com/prometheus/client_golang/prometheus"
	"log/slog"
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestEventReactionRecovery(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewCompetitionRepository(pool)
	id := common.NewEventID()
	event := competition.Event{ID: id, Game: competition.GameDota2, Provider: "PANDASCORE", ExternalID: "recover", Name: "fixture", Status: competition.EventUpcoming}
	abort := errors.New("abort")
	save := func(ctx context.Context) error {
		if _, err := repo.SaveEvent(ctx, event); err != nil {
			return err
		}
		return repo.QueueEventReaction(ctx, id, false)
	}
	err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
		if err := save(ctx); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if got, err := repo.FindEvent(ctx, id); err != nil || got != nil {
		t.Fatal("commit after abort", err)
	}
	if err := pg.RunInTx(ctx, pool, save); err != nil {
		t.Fatal(err)
	}
	claim := func(want bool) int64 {
		got, closing, rev, err := repo.ClaimEventReaction(ctx)
		if err != nil || got != id || closing != want || rev == 0 {
			t.Fatal("claim", err)
		}
		return rev
	}
	empty := func() {
		if _, _, rev, err := repo.ClaimEventReaction(ctx); err != nil || rev != 0 {
			t.Fatal("unexpected claim", err)
		}
	}
	expire := func() {
		if _, err := pool.Exec(ctx, "UPDATE event_reaction SET due_at=now()-interval '1 second' WHERE event_id=$1", id.Value); err != nil {
			t.Fatal(err)
		}
	}
	old := claim(false)
	empty()
	expire()
	repo = pg.NewCompetitionRepository(pool)
	current := claim(false)
	if err := repo.FinishEventReaction(ctx, id, old, true); err == nil {
		t.Fatal("accepted expired lease")
	}
	if err := repo.QueueEventReaction(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishEventReaction(ctx, id, current, true); err == nil {
		t.Fatal("lost completion")
	}
	for range 8 {
		if err := repo.FinishEventReaction(ctx, id, claim(true), false); err != nil {
			t.Fatal(err)
		}
		empty()
		expire()
	}
	empty()
	if err := repo.QueueEventReaction(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishEventReaction(ctx, id, claim(true), true); err != nil {
		t.Fatal(err)
	}
	empty()
}

type discoveryFeed struct {
	competition.DataProvider
	events []competition.Event
}

func (*discoveryFeed) ProviderName() string { return "PANDASCORE" }
func (f *discoveryFeed) UpcomingEvents(context.Context) ([]competition.Event, error) {
	return f.events, nil
}

func TestDiscoveryRepeatedBatchUsesBoundedPool(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewCompetitionRepository(pool)
	feed := &discoveryFeed{}
	for i := range 32 {
		game := competition.GameCS2
		if i%2 == 1 {
			game = competition.GameDota2
		}
		feed.events = append(feed.events, competition.Event{ID: common.NewEventID(), Game: game, Provider: "PANDASCORE", ExternalID: fmt.Sprint(i), Name: "Fixture", Status: competition.EventUpcoming, Tier: competition.TierS})
	}
	clock := common.SystemUTCClock()
	gateway, err := app.NewCompetitionProviderGateway([]competition.DataProvider{feed}, app.ProviderRoutingConfig{Order: []string{"PANDASCORE"}}, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	syncer := app.CompetitionSynchronization{Catalog: repo, Gateway: gateway, Reactions: repo, Lock: pg.NewClusterLock(pool), Metrics: app.NewMetrics(prometheus.NewRegistry()), Log: slog.Default(), Clock: clock, RunTx: func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) }}
	syncer.DiscoverEvents(ctx)
	before := pool.Stat().AcquireCount()
	syncer.DiscoverEvents(ctx)
	if n := pool.Stat().AcquireCount() - before; n > 4 {
		t.Fatalf("unchanged feed acquired %d connections", n)
	}
	feed.events[1].Name = "Revised"
	syncer.DiscoverEvents(ctx)
	var count, reactions int
	if err := pool.QueryRow(ctx, `SELECT count(*),(SELECT count(*) FROM event_reaction) FROM tournament_event`).Scan(&count, &reactions); err != nil || count != 32 || reactions != 32 {
		t.Fatalf("events=%d reactions=%d err=%v", count, reactions, err)
	}
	got, err := repo.FindEvent(ctx, feed.events[1].ID)
	if err != nil || got == nil || got.Name != "Revised" {
		t.Fatal("missed correction", err)
	}
}
