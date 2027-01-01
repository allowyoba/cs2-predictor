// Package app is the composition root: config loading, the multi-provider
// gateway, scheduled jobs, the outbox dispatcher, and the HTTP server. It
// may import any domain or adapter package — nothing may import app.
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// ProviderRoutingConfig controls provider order, health thresholds, and
// circuit-breaker backoff (env vars COMPETITION_PROVIDERS_*).
type ProviderRoutingConfig struct {
	Order              []string
	HealthStartupGrace time.Duration
	HealthMaxStaleness time.Duration

	// CircuitBreakerThreshold is the number of consecutive failures a
	// provider must accumulate before its circuit opens: further calls are
	// short-circuited (skipped without an HTTP round trip) until the
	// backoff delay elapses. Zero (the zero value) disables the breaker
	// entirely — every call is always attempted, which is also what every
	// existing bare ProviderRoutingConfig{...} literal in tests gets.
	CircuitBreakerThreshold int
	// CircuitBreakerBaseDelay is how long the circuit stays open after the
	// threshold is first crossed; CircuitBreakerMaxDelay caps the delay as
	// it doubles with each further consecutive failure.
	CircuitBreakerBaseDelay time.Duration
	CircuitBreakerMaxDelay  time.Duration
}

func DefaultProviderRoutingConfig() ProviderRoutingConfig {
	return ProviderRoutingConfig{
		Order:                   []string{"PANDASCORE"},
		HealthStartupGrace:      2 * time.Minute,
		HealthMaxStaleness:      2 * time.Hour,
		CircuitBreakerThreshold: 3,
		CircuitBreakerBaseDelay: 30 * time.Second,
		CircuitBreakerMaxDelay:  15 * time.Minute,
	}
}

// ProviderMetrics is an optional hook for recording per-call metrics
// (wired to Prometheus counters/timers in the app composition). A nil
// ProviderMetrics is a no-op.
type ProviderMetrics interface {
	RecordCall(provider, operation, result string, duration time.Duration)
}

// CompetitionProviderGateway is the only entry point from scheduled
// synchronization to external feeds — calls are global, never scoped to a
// Telegram chat. Providers are tried in configured order with automatic
// fallback to the next one on failure.
type CompetitionProviderGateway struct {
	config          ProviderRoutingConfig
	providersByName map[string]competition.DataProvider
	metrics         ProviderMetrics
	clock           common.Clock
	startedAt       time.Time

	// health, when set, is told about the two transitions worth alerting
	// on: a provider's circuit opening, and its first success afterwards.
	// Optional — nil means nobody is listening.
	health                            common.ProviderHealthObserver
	freshness                         ProviderFreshness
	sharedSuccess, nextFreshnessCheck time.Time

	mu               sync.Mutex
	lastSuccess      map[string]time.Time
	pendingSuccess   map[string]time.Time
	lastFailure      time.Time
	failureStreak    map[string]int
	circuitOpenUntil map[string]time.Time
	circuitProbes    map[string]bool
	circuitEpoch     map[string]uint64
}

// ObserveHealth attaches the observer after construction, since the
// alerter it belongs to needs the outbox, which is wired later than the
// gateway. Not concurrency-guarded on purpose: it is a composition-root
// call, made before any job can reach the gateway.
func (g *CompetitionProviderGateway) ObserveHealth(observer common.ProviderHealthObserver) {
	g.health = observer
}

// ErrProvidersUnavailable is returned when every configured provider failed
// for a single logical call.
type ErrProvidersUnavailable struct {
	Operation  string
	Errors     []error
	partialErr error
}

func (e *ErrProvidersUnavailable) Error() string {
	return fmt.Sprintf("all competition providers failed for %s: %v", e.Operation, e.Errors)
}

func (e *ErrProvidersUnavailable) Unwrap() []error { return e.Errors }

// NewCompetitionProviderGateway validates that every provider named in
// config.Order is present in providers and that there are no duplicate
// provider names.
func NewCompetitionProviderGateway(providers []competition.DataProvider, config ProviderRoutingConfig, metrics ProviderMetrics, clock common.Clock) (*CompetitionProviderGateway, error) {
	byName := map[string]competition.DataProvider{}
	for _, p := range providers {
		name := strings.ToUpper(p.ProviderName())
		if _, dup := byName[name]; dup {
			return nil, fmt.Errorf("duplicate competition providers: %s", name)
		}
		byName[name] = p
	}
	var missing []string
	for _, name := range config.Order {
		if _, ok := byName[strings.ToUpper(name)]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("configured competition providers are unavailable: %v", missing)
	}
	return &CompetitionProviderGateway{
		config: config, providersByName: byName, metrics: metrics, clock: clock,
		startedAt: clock.Now(), lastSuccess: map[string]time.Time{},
		failureStreak: map[string]int{}, circuitOpenUntil: map[string]time.Time{}, circuitProbes: map[string]bool{}, circuitEpoch: map[string]uint64{},
	}, nil
}

func (g *CompetitionProviderGateway) UpcomingEvents(ctx context.Context) ([]competition.Event, error) {
	return execute(ctx, g, "events", "", func(p competition.DataProvider) ([]competition.Event, error) {
		return p.UpcomingEvents(ctx)
	})
}

// Matches groups events by their own provider and, for each group, tries
// that provider first before falling through the configured order. A
// group's failure (including its provider's circuit being open) does NOT
// abort the whole call: the remaining groups are still tried, so a single
// exhausted/failing provider can't also drop matches that belong to a
// different, healthy provider's events. The return value can carry both a
// non-empty match slice AND a non-nil error — that error still signals
// something needs attention, but callers should persist the matches that
// did come back rather than discard them.
func (g *CompetitionProviderGateway) Matches(ctx context.Context, events []competition.Event) ([]competition.Match, error) {
	return g.matches(ctx, events, false)
}

type fullMatchProvider interface {
	FullMatches(context.Context, []competition.Event) ([]competition.Match, error)
}

func (g *CompetitionProviderGateway) matches(ctx context.Context, events []competition.Event, full bool) ([]competition.Match, error) {
	if len(events) == 0 {
		return nil, nil
	}
	byProvider := map[string][]competition.Event{}
	var order []string
	for _, e := range events {
		key := strings.ToUpper(e.Provider)
		if _, seen := byProvider[key]; !seen {
			order = append(order, key)
		}
		byProvider[key] = append(byProvider[key], e)
	}

	var all []competition.Match
	var errs []error
	var failed []common.EventID
	someFetched := false
	for _, preferred := range order {
		group := byProvider[preferred]
		matches, err := execute(ctx, g, "matches", preferred, func(p competition.DataProvider) ([]competition.Match, error) {
			if provider, ok := p.(fullMatchProvider); full && ok {
				return provider.FullMatches(ctx, group)
			}
			return p.Matches(ctx, group)
		})
		all = append(all, matches...)
		if err == nil {
			someFetched = true
			continue
		}
		errs = append(errs, fmt.Errorf("provider group %s: %w", preferred, err))
		if partial, ok := errors.AsType[*competition.PartialMatchFetchError](partialProviderError(err)); ok {
			someFetched = true
			failed = append(failed, partial.FailedEventIDs...)
			continue
		}
		for _, event := range group {
			failed = append(failed, event.ID)
		}
	}
	if len(errs) > 0 {
		err := fmt.Errorf("matches failed for %d/%d provider group(s): %w", len(errs), len(order), errors.Join(errs...))
		if someFetched {
			return all, &competition.PartialMatchFetchError{FailedEventIDs: failed, Cause: err}
		}
		return all, err
	}
	return all, nil
}

func partialProviderError(err error) error {
	if unavailable, ok := errors.AsType[*ErrProvidersUnavailable](err); ok {
		return unavailable.partialErr
	}
	return nil
}

func (g *CompetitionProviderGateway) orderedProviders(preferred string) []competition.DataProvider {
	var out []competition.DataProvider
	if preferred != "" {
		if p, ok := g.providersByName[preferred]; ok {
			out = append(out, p)
		}
	}
	for _, name := range g.config.Order {
		name = strings.ToUpper(name)
		if name == preferred {
			continue
		}
		out = append(out, g.providersByName[name])
	}
	return out
}

func execute[T any](ctx context.Context, g *CompetitionProviderGateway, operation, preferred string, call func(competition.DataProvider) ([]T, error)) ([]T, error) {
	var partial []T
	var partialErr error
	var errs []error
	for _, provider := range g.orderedProviders(preferred) {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		name := provider.ProviderName()
		epoch, release, blocked := g.beginProviderCall(name)
		if blocked {
			g.record(name, operation, "circuit_open", 0)
			errs = append(errs, fmt.Errorf("%s: circuit waiting for recovery", name))
			continue
		}
		if release != nil {
			defer release()
		}

		start := g.clock.Now()
		result, err := call(provider)
		duration := g.clock.Now().Sub(start)
		if err == nil {
			g.record(name, operation, "success", duration)
			g.recordSuccess(ctx, name, epoch)
			return result, nil
		}
		_, partialBatch := errors.AsType[*competition.PartialMatchFetchError](err)
		hasPartial := partialBatch || len(result) > 0
		if canceled := ctx.Err(); canceled != nil {
			if hasPartial && partialErr == nil {
				partial, partialErr = result, err
			}
			g.record(name, operation, "canceled", duration)
			errs = append(errs, errors.Join(err, canceled))
			break
		}
		quotaExhausted := errors.Is(err, competition.ErrProviderQuota)
		if hasPartial {
			if partialErr == nil {
				partial, partialErr = result, err
			}
			g.record(name, operation, "partial", duration)
			g.recordSuccess(ctx, name, epoch)
		} else if quotaExhausted {
			g.record(name, operation, "quota_exhausted", duration)
		} else {
			g.record(name, operation, "failure", duration)
		}
		errs = append(errs, err)
		g.recordProviderError(ctx, name, epoch, err, !hasPartial && !quotaExhausted)
	}
	return partial, &ErrProvidersUnavailable{Operation: operation, Errors: errs, partialErr: partialErr}
}

func (g *CompetitionProviderGateway) record(provider, operation, result string, d time.Duration) {
	if g.metrics != nil {
		g.metrics.RecordCall(provider, operation, result, d)
	}
}

// beginProviderCall permits only one recovery probe after the backoff expires.
func (g *CompetitionProviderGateway) beginProviderCall(provider string) (epoch uint64, release func(), blocked bool) {
	if g.config.CircuitBreakerThreshold <= 0 {
		return 0, nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	epoch = g.circuitEpoch[provider]
	until, ok := g.circuitOpenUntil[provider]
	if !ok {
		return epoch, nil, false
	}
	if g.clock.Now().Before(until) || g.circuitProbes[provider] {
		return epoch, nil, true
	}
	g.circuitProbes[provider] = true
	return epoch, func() {
		g.mu.Lock()
		delete(g.circuitProbes, provider)
		g.mu.Unlock()
	}, false
}

// recordSuccess resets the failure streak and closes the circuit.
func (g *CompetitionProviderGateway) recordSuccess(ctx context.Context, provider string, epoch uint64) {
	g.mu.Lock()
	if g.circuitEpoch[provider] != epoch {
		g.mu.Unlock()
		return
	}
	_, wasOpen := g.circuitOpenUntil[provider]
	at := g.clock.Now()
	g.lastSuccess[provider] = at
	g.lastFailure = time.Time{}
	g.failureStreak[provider] = 0
	delete(g.circuitOpenUntil, provider)
	g.mu.Unlock()

	g.persistSuccess(ctx, provider, at)

	// Reported outside the lock: an observer enqueues into the outbox, and
	// nothing that touches the database belongs under this mutex.
	if wasOpen && g.health != nil {
		alertCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		g.health.ProviderRecovered(alertCtx, provider)
	}
}

// recordProviderError bumps the provider's consecutive-failure streak and, once
// it reaches CircuitBreakerThreshold, opens (or re-opens, doubling the
// delay each additional failure, capped at CircuitBreakerMaxDelay) its
// circuit.
func (g *CompetitionProviderGateway) recordProviderError(ctx context.Context, provider string, epoch uint64, err error, countFailure bool) {
	g.mu.Lock()
	if g.circuitEpoch[provider] != epoch {
		g.mu.Unlock()
		return
	}
	g.lastFailure = g.clock.Now()
	if !countFailure || g.config.CircuitBreakerThreshold <= 0 {
		g.mu.Unlock()
		return
	}
	g.failureStreak[provider]++
	streak := g.failureStreak[provider]
	if streak < g.config.CircuitBreakerThreshold {
		g.mu.Unlock()
		return
	}

	exp := streak - g.config.CircuitBreakerThreshold
	if exp > 30 { // guards against a shift large enough to overflow/wrap a time.Duration
		exp = 30
	}
	delay := g.config.CircuitBreakerBaseDelay << exp
	if delay <= 0 || delay > g.config.CircuitBreakerMaxDelay {
		delay = g.config.CircuitBreakerMaxDelay
	}
	_, alreadyOpen := g.circuitOpenUntil[provider]
	g.circuitOpenUntil[provider] = g.clock.Now().Add(delay)
	g.circuitEpoch[provider]++
	lastFailure := fmt.Sprintf("%s: %v", provider, err)
	g.mu.Unlock()

	// Only the transition, and only outside the lock: an already-open
	// circuit re-opening on the next retry is the same outage, not a new
	// one, and an observer writes to the database.
	if !alreadyOpen && g.health != nil {
		alertCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		g.health.ProviderDown(alertCtx, provider, streak, lastFailure)
	}
}

// HealthStatus is the three-state health of the gateway: UNKNOWN (no call
// has succeeded yet, within the startup grace period), DOWN, or UP.
type HealthStatus string

const (
	HealthUnknown HealthStatus = "UNKNOWN"
	HealthDown    HealthStatus = "DOWN"
	HealthUp      HealthStatus = "UP"
)

// Health reports UNKNOWN during the configured startup grace period if no
// call has ever succeeded, DOWN once that grace period has elapsed with
// still no success (or once the last success is older than
// HealthMaxStaleness), and UP otherwise.
func (g *CompetitionProviderGateway) Health() (HealthStatus, map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.clock.Now()
	newestSuccess := g.sharedSuccess
	for _, t := range g.lastSuccess {
		if t.After(newestSuccess) {
			newestSuccess = t
		}
	}
	lastFailure := "none"
	if !g.lastFailure.IsZero() {
		lastFailure = g.lastFailure.UTC().Format(time.RFC3339)
	}
	openCircuits := make(map[string]string, len(g.circuitOpenUntil))
	for provider, until := range g.circuitOpenUntil {
		openCircuits[provider] = until.Format(time.RFC3339)
	}
	details := map[string]any{"configured": g.config.Order, "lastFailure": lastFailure, "openCircuits": openCircuits}

	return g.config.freshnessStatus(now, g.startedAt, newestSuccess, details), details
}

func (cfg ProviderRoutingConfig) freshnessStatus(now, startedAt, newestSuccess time.Time, details map[string]any) HealthStatus {
	if newestSuccess.IsZero() {
		details["lastSuccess"] = "never"
		if now.Before(startedAt.Add(cfg.HealthStartupGrace)) {
			return HealthUnknown
		}
		return HealthDown
	}
	details["lastSuccess"] = newestSuccess.UTC().Format(time.RFC3339)
	if newestSuccess.Add(cfg.HealthMaxStaleness).After(now) {
		return HealthUp
	}
	return HealthDown
}
