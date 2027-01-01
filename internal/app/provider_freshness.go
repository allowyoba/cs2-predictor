package app

import (
	"context"
	"maps"
	"strings"
	"time"

	"cybersport-predictor/internal/platform/common"
)

type ProviderFreshness interface {
	RecordProviderSuccess(context.Context, string, time.Time) error
	LastProviderSuccess(context.Context, []string, time.Time, time.Time) (time.Time, error)
}

// Set before starting the collectors.
func (g *CompetitionProviderGateway) TrackFreshness(store ProviderFreshness) {
	g.freshness = store
	g.pendingSuccess = make(map[string]time.Time)
}

func (g *CompetitionProviderGateway) persistSuccess(ctx context.Context, name string, at time.Time) {
	if g.freshness == nil {
		return
	}
	save, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	err := g.freshness.RecordProviderSuccess(save, name, at)
	g.mu.Lock()
	if err == nil && !at.Before(g.pendingSuccess[name]) {
		delete(g.pendingSuccess, name)
	} else if err != nil && at.Equal(g.lastSuccess[name]) {
		g.pendingSuccess[name] = at
	}
	g.mu.Unlock()
	if err != nil {
		g.record(name, "freshness", "write_error", 0)
	}
}

// A failed write must never cause another provider request or advance the timestamp.
func (g *CompetitionProviderGateway) retryFreshness(ctx context.Context) {
	if g == nil || g.freshness == nil {
		return
	}
	g.mu.Lock()
	pending := maps.Clone(g.pendingSuccess)
	g.mu.Unlock()
	for name, at := range pending {
		if ctx.Err() != nil {
			return
		}
		if g.clock.Now().After(at.Add(g.config.HealthMaxStaleness)) {
			g.mu.Lock()
			if g.pendingSuccess[name].Equal(at) {
				delete(g.pendingSuccess, name)
			}
			g.mu.Unlock()
			continue
		}
		g.persistSuccess(ctx, name, at)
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
	providers := g.config.providerNames()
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

func (cfg ProviderRoutingConfig) providerNames() []string {
	providers := make([]string, 0, len(cfg.Order))
	for _, name := range cfg.Order {
		providers = append(providers, strings.ToUpper(name))
	}
	return providers
}

// OperatorHealth never contacts a provider. Stale observations still have a useful age.
func OperatorHealth(g *CompetitionProviderGateway, store ProviderFreshness, cfg ProviderRoutingConfig, clock common.Clock) func(context.Context) (HealthStatus, map[string]any, error) {
	started := clock.Now()
	providers := cfg.providerNames()
	return func(ctx context.Context) (HealthStatus, map[string]any, error) {
		details := map[string]any{}
		if g != nil {
			status, local := g.Health()
			if local["lastSuccess"] != "never" || store == nil {
				return status, local, nil
			}
			details = local
		}
		now := clock.Now()
		read, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		at, err := store.LastProviderSuccess(read, providers, time.Time{}, now)
		if err != nil {
			return HealthUnknown, nil, err
		}
		return cfg.freshnessStatus(now, started, at, details), details, nil
	}
}
