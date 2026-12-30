//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
)

type freshnessProvider struct {
	competition.DataProvider
	calls int
	fail  bool
}

func (p *freshnessProvider) ProviderName() string { return "PANDASCORE" }
func (p *freshnessProvider) UpcomingEvents(context.Context) ([]competition.Event, error) {
	p.calls++
	if p.fail {
		return nil, competition.ErrProviderQuota
	}
	return nil, nil
}

func TestReadinessRestoresOnlyFreshSuccessfulCollection(t *testing.T) {
	pool, ctx := newTestPool(t)
	now := time.Now().UTC().Truncate(time.Second)
	clock := &oddsTestClock{now: now}
	src := &freshnessProvider{fail: true}
	cfg := app.DefaultProviderRoutingConfig()
	cfg.HealthStartupGrace = 0
	repo := pg.NewCompetitionRepository(pool)
	start := func() *app.CompetitionProviderGateway {
		t.Helper()
		g, err := app.NewCompetitionProviderGateway([]competition.DataProvider{src}, cfg, nil, clock)
		if err != nil {
			t.Fatal(err)
		}
		g.TrackFreshness(pg.NewCompetitionRepository(pool))
		return g
	}
	check := func(g *app.CompetitionProviderGateway, want app.HealthStatus) {
		t.Helper()
		before := src.calls
		status, _ := g.Readiness(ctx)
		if status != want || before != src.calls {
			t.Fatalf("status=%s expected=%s, calls=%d", status, want, src.calls-before)
		}
	}
	for name, at := range map[string]time.Time{"OTHER": now, "PANDASCORE": now.Add(-3 * time.Hour)} {
		if err := repo.RecordProviderSuccess(ctx, name, at); err != nil {
			t.Fatal(err)
		}
	}
	collector := start()
	check(collector, app.HealthDown)
	if _, err := collector.UpcomingEvents(ctx); err == nil {
		t.Fatal("expected quota failure")
	}
	check(start(), app.HealthDown)
	peer := start()
	check(peer, app.HealthDown)
	src.fail = false
	if _, err := collector.UpcomingEvents(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordProviderSuccess(ctx, "pandascore", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	clock.now = now.Add(16 * time.Second)
	check(peer, app.HealthUp)
	restarted := start()
	check(restarted, app.HealthUp)
	clock.now = now.Add(cfg.HealthMaxStaleness + time.Second)
	check(restarted, app.HealthDown)
	check(start(), app.HealthDown)
	if err := repo.RecordProviderSuccess(ctx, "PANDASCORE", clock.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(start(), app.HealthDown)
}
