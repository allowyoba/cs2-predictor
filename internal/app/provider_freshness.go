package app

import (
	"context"
	"strings"
	"time"
)

type ProviderFreshness interface {
	RecordProviderSuccess(context.Context, string, time.Time) error
	LastProviderSuccess(context.Context, []string, time.Time, time.Time) (time.Time, error)
}

// Set before starting the collectors.
func (g *CompetitionProviderGateway) TrackFreshness(store ProviderFreshness) {
	g.freshness = store
}

func (g *CompetitionProviderGateway) persistSuccess(ctx context.Context, name string, at time.Time) {
	if g.freshness == nil {
		return
	}
	save, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := g.freshness.RecordProviderSuccess(save, name, at); err != nil {
		g.record(name, "freshness", "write_error", 0)
	}
}

// Read only when the process has no fresh observation of its own.
func (g *CompetitionProviderGateway) Readiness(ctx context.Context) (HealthStatus, map[string]any) {
	status, details := g.Health()
	if status == HealthUp || g.freshness == nil {
		return status, details
	}
	now := g.clock.Now()
	g.mu.Lock()
	if now.Before(g.nextFreshnessCheck) {
		g.mu.Unlock()
		return status, details
	}
	g.nextFreshnessCheck = now.Add(15 * time.Second)
	g.mu.Unlock()
	providers := make([]string, 0, len(g.config.Order))
	for _, name := range g.config.Order {
		providers = append(providers, strings.ToUpper(name))
	}
	read, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	at, err := g.freshness.LastProviderSuccess(read, providers, now.Add(-g.config.HealthMaxStaleness), now)
	if err == nil && !at.IsZero() && !at.After(now) && !at.Before(now.Add(-g.config.HealthMaxStaleness)) {
		g.mu.Lock()
		if at.After(g.sharedSuccess) {
			g.sharedSuccess = at
		}
		g.mu.Unlock()
	}
	return g.Health()
}
