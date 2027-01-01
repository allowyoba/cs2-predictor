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

func TestOperatorHealthWithoutProviderRequests(t *testing.T) {
	pool, ctx := newTestPool(t)
	now := time.Now().UTC().Truncate(time.Second)
	clock := &oddsTestClock{now: now}
	cfg := app.DefaultProviderRoutingConfig()
	repo := pg.NewCompetitionRepository(pool)
	src := &freshnessProvider{fail: true}
	g, err := app.NewCompetitionProviderGateway([]competition.DataProvider{src}, cfg, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	split := app.OperatorHealth(nil, repo, cfg, clock)
	compact := app.OperatorHealth(g, repo, cfg, clock)
	check := func(want app.HealthStatus, last string) {
		t.Helper()
		before := src.calls
		for _, read := range []func(context.Context) (app.HealthStatus, map[string]any, error){split, compact} {
			status, details, err := read(ctx)
			if err != nil || status != want || details["lastSuccess"] != last || src.calls != before {
				t.Fatalf("status=%s want %s, calls=%d, error=%v", status, want, src.calls-before, err)
			}
		}
	}
	check(app.HealthUnknown, "never")
	if err := repo.RecordProviderSuccess(ctx, "OTHER", now); err != nil {
		t.Fatal(err)
	}
	clock.now = now.Add(cfg.HealthStartupGrace)
	check(app.HealthDown, "never")
	if err := repo.RecordProviderSuccess(ctx, "PANDASCORE", now); err != nil {
		t.Fatal(err)
	}
	check(app.HealthUp, now.Format(time.RFC3339))
	clock.now = now.Add(cfg.HealthMaxStaleness)
	check(app.HealthDown, now.Format(time.RFC3339))
	if _, err := g.UpcomingEvents(ctx); err == nil {
		t.Fatal("expected quota failure")
	}
	_, details, err := compact(ctx)
	if err != nil || details["lastFailure"] != clock.now.Format(time.RFC3339) {
		t.Fatal("expected only the failure time")
	}
	if err := repo.RecordProviderSuccess(ctx, "PANDASCORE", clock.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(app.HealthDown, "never")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := split(canceled); err == nil {
		t.Fatal("cancelled lookup reported success")
	}
}
