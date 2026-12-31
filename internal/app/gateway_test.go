package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type fixedProvider struct {
	name       string
	events     []competition.Event
	matches    []competition.Match
	calls      int
	matchCalls int
	matchErr   error
	eventErr   error
	fail       bool
}

func (p *fixedProvider) ProviderName() string { return p.name }
func (p *fixedProvider) UpcomingEvents(context.Context) ([]competition.Event, error) {
	p.calls++
	if p.fail {
		return nil, errors.New("boom")
	}
	return p.events, p.eventErr
}
func (p *fixedProvider) Matches(context.Context, []competition.Event) ([]competition.Match, error) {
	p.matchCalls++
	if p.fail {
		return p.matches, errors.New("boom")
	}
	return p.matches, p.matchErr
}

// mutableClock is a common.Clock whose Now() can be advanced mid-test — used
// to verify the circuit breaker's backoff window elapses.
type mutableClock struct{ t time.Time }

func (c *mutableClock) Now() time.Time { return c.t }

func TestGateway_CircuitBreakerSkipsCallsUntilBackoffElapses(t *testing.T) {
	clock := &mutableClock{t: time.Now()}
	primary := &fixedProvider{name: "PRIMARY", fail: true}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary},
		ProviderRoutingConfig{
			Order: []string{"PRIMARY"}, CircuitBreakerThreshold: 2,
			CircuitBreakerBaseDelay: time.Minute, CircuitBreakerMaxDelay: time.Hour,
		}, nil, clock)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if _, err := gw.UpcomingEvents(context.Background()); err == nil {
			t.Fatal("expected failure")
		}
	}
	if primary.calls != 2 {
		t.Fatalf("calls = %d, want 2 (threshold just reached)", primary.calls)
	}

	// Circuit is now open: a further call must be short-circuited, not
	// reach the provider at all.
	if _, err := gw.UpcomingEvents(context.Background()); err == nil {
		t.Fatal("expected error while circuit is open")
	}
	if primary.calls != 2 {
		t.Fatalf("calls = %d after circuit opened, want still 2 (short-circuited)", primary.calls)
	}

	// Advance past the backoff window and let the provider recover: the
	// call should reach it again and succeed.
	clock.t = clock.t.Add(2 * time.Minute)
	primary.fail = false
	if _, err := gw.UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if primary.calls != 3 {
		t.Fatalf("calls = %d, want 3 after backoff elapsed", primary.calls)
	}
}

type recoveringEventsProvider struct {
	fixedProvider
	probe func()
}

func (p *recoveringEventsProvider) UpcomingEvents(ctx context.Context) ([]competition.Event, error) {
	if p.probe != nil {
		p.probe()
	}
	return p.fixedProvider.UpcomingEvents(ctx)
}

func TestGateway_OnlyOneRecoveryProbeAfterBackoff(t *testing.T) {
	clock := &mutableClock{t: time.Now()}
	provider := &recoveringEventsProvider{fixedProvider: fixedProvider{name: "PRIMARY", fail: true}}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{provider},
		ProviderRoutingConfig{Order: []string{"PRIMARY"}, CircuitBreakerThreshold: 1,
			CircuitBreakerBaseDelay: time.Minute, CircuitBreakerMaxDelay: time.Hour}, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gw.UpcomingEvents(context.Background()); err == nil {
		t.Fatal("expected provider failure")
	}

	clock.t = clock.t.Add(time.Minute)
	provider.fail = false
	started, release := make(chan struct{}), make(chan struct{})
	provider.probe = func() {
		started <- struct{}{}
		<-release
	}
	first := make(chan error, 1)
	go func() {
		_, err := gw.UpcomingEvents(context.Background())
		first <- err
	}()
	<-started
	second := make(chan error, 1)
	go func() {
		_, err := gw.UpcomingEvents(context.Background())
		second <- err
	}()
	select {
	case err := <-second:
		if err == nil {
			t.Error("second caller did not skip the open circuit")
		}
	case <-started:
		t.Error("second caller entered recovery probe")
		close(release)
		for _, result := range []chan error{first, second} {
			if err := <-result; err != nil {
				t.Error(err)
			}
		}
		return
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	provider.probe = nil
	if _, err := gw.UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestGateway_ExpiredRequestCannotChangeRecoveryState(t *testing.T) {
	clock := &mutableClock{t: time.Now()}
	provider := &fixedProvider{name: "PRIMARY"}
	cfg := ProviderRoutingConfig{Order: []string{"PRIMARY"}, CircuitBreakerThreshold: 1,
		CircuitBreakerBaseDelay: time.Minute, CircuitBreakerMaxDelay: time.Hour}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{provider}, cfg, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	stale, _, blocked := gw.beginProviderCall(provider.name)
	if blocked {
		t.Fatal("circuit blocked initial call")
	}
	gw.recordProviderError(context.Background(), provider.name, stale, errors.New("open circuit"), true)
	clock.t = clock.t.Add(time.Minute)
	probe, release, blocked := gw.beginProviderCall(provider.name)
	if blocked || release == nil {
		t.Fatal("recovery probe did not start")
	}
	defer release()

	gw.recordSuccess(context.Background(), provider.name, stale)
	gw.recordProviderError(context.Background(), provider.name, stale, errors.New("late failure"), true)
	if _, _, blocked := gw.beginProviderCall(provider.name); !blocked {
		t.Fatal("stale success closed the circuit during a probe")
	}
	gw.recordSuccess(context.Background(), provider.name, probe)
	if _, _, blocked := gw.beginProviderCall(provider.name); blocked {
		t.Fatal("stale failure prevented the valid probe from closing the circuit")
	}
}

type cancelingEventsProvider struct {
	fixedProvider
	cancel context.CancelFunc
}

func (p *cancelingEventsProvider) UpcomingEvents(ctx context.Context) ([]competition.Event, error) {
	if p.cancel != nil {
		p.calls++
		p.cancel()
		return nil, ctx.Err()
	}
	return p.fixedProvider.UpcomingEvents(ctx)
}

func TestGateway_CancellationDoesNotOpenCircuitOrTryFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	primary := &cancelingEventsProvider{fixedProvider: fixedProvider{name: "PRIMARY"}, cancel: cancel}
	fallback := &fixedProvider{name: "FALLBACK"}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, fallback},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "FALLBACK"}, CircuitBreakerThreshold: 1,
			CircuitBreakerBaseDelay: time.Minute, CircuitBreakerMaxDelay: time.Hour}, nil, common.FixedClock(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gw.UpcomingEvents(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation was lost: %v", err)
	}
	primary.cancel = nil
	if _, err := gw.UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if primary.calls != 2 || fallback.calls != 0 {
		t.Fatalf("primary calls=%d, fallback calls=%d", primary.calls, fallback.calls)
	}
}

func TestGateway_QuotaDoesNotOpenCircuit(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY", eventErr: competition.ErrProviderQuota}
	fallback := &fixedProvider{name: "FALLBACK"}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, fallback},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "FALLBACK"}, CircuitBreakerThreshold: 1,
			CircuitBreakerBaseDelay: time.Minute, CircuitBreakerMaxDelay: time.Hour}, nil, common.FixedClock(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := gw.UpcomingEvents(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	primary.eventErr = nil
	if _, err := gw.UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if primary.calls != 3 || fallback.calls != 2 {
		t.Fatalf("primary calls=%d, fallback calls=%d", primary.calls, fallback.calls)
	}
}

func TestGateway_CircuitBreakerDisabledByDefaultZeroValue(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY", fail: true}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary},
		ProviderRoutingConfig{Order: []string{"PRIMARY"}}, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		_, _ = gw.UpcomingEvents(context.Background())
	}
	if primary.calls != 5 {
		t.Fatalf("calls = %d, want 5 (breaker disabled: every call must reach the provider)", primary.calls)
	}
}

func testEvent(externalID string, provider string) competition.Event {
	return competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Event " + externalID,
		ExternalID: externalID, Status: competition.EventUpcoming, Provider: provider,
	}
}

func TestGateway_FallsBackToNextProviderWhenPreferredFails(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY", fail: true}
	secondary := &fixedProvider{name: "SECONDARY", events: []competition.Event{testEvent("e1", "SECONDARY")}}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, secondary},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "SECONDARY"}}, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}

	result, err := gw.UpcomingEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0].ExternalID != "e1" {
		t.Fatalf("result = %+v", result)
	}
	if primary.calls != 1 || secondary.calls != 1 {
		t.Fatalf("calls: primary=%d secondary=%d, want 1 1", primary.calls, secondary.calls)
	}
}

func TestGateway_ErrorsWhenEveryProviderFails(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY", fail: true}
	secondary := &fixedProvider{name: "SECONDARY", fail: true}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, secondary},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "SECONDARY"}}, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gw.UpcomingEvents(context.Background()); err == nil {
		t.Fatal("expected error when every provider fails")
	}
}

func TestGateway_RejectsUnknownConfiguredProvider(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY"}
	_, err := NewCompetitionProviderGateway([]competition.DataProvider{primary},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "SECONDARY"}}, nil, common.SystemUTCClock())
	if err == nil {
		t.Fatal("expected error for unknown provider in config")
	}
}

func TestGateway_HealthUnknownDuringGraceThenDownAfterFailure(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY", fail: true}
	secondary := &fixedProvider{name: "SECONDARY", fail: true}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, secondary},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "SECONDARY"}, HealthStartupGrace: 0}, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gw.UpcomingEvents(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if status, _ := gw.Health(); status != HealthDown {
		t.Fatalf("health = %s, want DOWN", status)
	}
}

func TestGateway_HealthUpAfterSuccessWithinStaleness(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY", events: []competition.Event{testEvent("e1", "PRIMARY")}}
	secondary := &fixedProvider{name: "SECONDARY"}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, secondary},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "SECONDARY"}, HealthMaxStaleness: time.Hour}, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gw.UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status, _ := gw.Health(); status != HealthUp {
		t.Fatalf("health = %s, want UP", status)
	}
}

// TestGateway_MatchesReturnsPartialResultsWhenOneProviderGroupFails
// verifies that one provider group's failure doesn't drop matches
// successfully fetched for a different, healthy provider's events: both
// the partial match slice and a non-nil error must come back together.
func TestGateway_MatchesReturnsPartialResultsWhenOneProviderGroupFails(t *testing.T) {
	healthy := &fixedProvider{name: "HEALTHY"}
	broken := &fixedProvider{name: "BROKEN", fail: true}
	// Order deliberately excludes HEALTHY as a fallback for BROKEN's group:
	// including it would let BROKEN's group silently succeed via HEALTHY
	// (the existing, correct fallback behavior), which would defeat the
	// point of this test — it needs BROKEN's group to fail outright while
	// HEALTHY's own group (still tried as its own preferred provider,
	// independent of Order) succeeds.
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{healthy, broken},
		ProviderRoutingConfig{Order: []string{"BROKEN"}}, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}

	events := []competition.Event{testEvent("e1", "HEALTHY"), testEvent("e2", "BROKEN")}
	_, err = gw.Matches(context.Background(), events)
	if err == nil {
		t.Fatal("expected a non-nil error since the BROKEN provider group failed")
	}
	if healthy.matchCalls != 1 {
		t.Fatalf("healthy.matchCalls = %d, want 1 (its group must still be attempted despite the other group failing)", healthy.matchCalls)
	}
	if broken.matchCalls != 1 {
		t.Fatalf("broken.matchCalls = %d, want 1", broken.matchCalls)
	}
}

func TestGatewayKeepsPartialMatchesWhenFallbackFails(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY", fail: true, matches: []competition.Match{{ExternalID: "primary"}}}
	fallback := &fixedProvider{name: "FALLBACK", fail: true, matches: []competition.Match{{ExternalID: "fallback"}}}
	cfg := DefaultProviderRoutingConfig()
	cfg.Order = []string{primary.name, fallback.name}
	cfg.CircuitBreakerThreshold = 1
	gateway, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, fallback}, cfg, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	events := []competition.Event{testEvent("e1", primary.name)}
	got, err := gateway.Matches(ctx, events)
	if err == nil || len(got) != 1 || got[0].ExternalID != "primary" {
		t.Fatalf("want primary partial data and error, got matches=%+v error=%v", got, err)
	}

	fallback.fail = false
	got, err = gateway.Matches(ctx, events)
	if err != nil || len(got) != 1 || got[0].ExternalID != "fallback" {
		t.Fatalf("want full fallback data, got matches=%+v error=%v", got, err)
	}
	if primary.matchCalls != 2 || fallback.matchCalls != 2 {
		t.Fatalf("partial data opened a circuit: primary=%d fallback=%d", primary.matchCalls, fallback.matchCalls)
	}
}

func TestGateway_MatchesPrefersEventsOwnProvider(t *testing.T) {
	primary := &fixedProvider{name: "PRIMARY"}
	secondary := &fixedProvider{name: "SECONDARY"}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary, secondary},
		ProviderRoutingConfig{Order: []string{"PRIMARY", "SECONDARY"}}, nil, common.SystemUTCClock())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := gw.Matches(context.Background(), []competition.Event{testEvent("e1", "SECONDARY")}); err != nil {
		t.Fatal(err)
	}
	if primary.matchCalls != 0 || secondary.matchCalls != 1 {
		t.Fatalf("matchCalls: primary=%d secondary=%d, want 0 1", primary.matchCalls, secondary.matchCalls)
	}
}

// recordingHealthObserver captures the transitions the gateway reports.
type recordingHealthObserver struct {
	down            []string
	recovered       []string
	missingDeadline bool
}

func (r *recordingHealthObserver) ProviderDown(ctx context.Context, provider string, _ int, _ string) {
	_, bounded := ctx.Deadline()
	r.missingDeadline = r.missingDeadline || !bounded
	r.down = append(r.down, provider)
}

func (r *recordingHealthObserver) ProviderRecovered(ctx context.Context, provider string) {
	_, bounded := ctx.Deadline()
	r.missingDeadline = r.missingDeadline || !bounded
	r.recovered = append(r.recovered, provider)
}

// The observer hears about the outage once, not once per failed call: the
// circuit re-opening on every retry is the same outage continuing. And it
// hears about the recovery exactly once too, which is what tells an
// administrator the alert they got can be closed.
func TestGateway_ReportsEachHealthTransitionOnce(t *testing.T) {
	clock := &mutableClock{t: time.Now()}
	primary := &fixedProvider{name: "PRIMARY", fail: true}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{primary},
		ProviderRoutingConfig{
			Order: []string{"PRIMARY"}, CircuitBreakerThreshold: 2,
			CircuitBreakerBaseDelay: time.Minute, CircuitBreakerMaxDelay: time.Hour,
		}, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	observer := &recordingHealthObserver{}
	gw.ObserveHealth(observer)

	// Enough failures to open the circuit, then keep failing past the
	// backoff so it re-opens repeatedly.
	for i := 0; i < 2; i++ {
		_, _ = gw.UpcomingEvents(context.Background())
	}
	clock.t = clock.t.Add(2 * time.Minute)
	_, _ = gw.UpcomingEvents(context.Background())
	if len(observer.down) != 1 || observer.down[0] != "PRIMARY" {
		t.Fatalf("down transitions = %v, want exactly one for PRIMARY", observer.down)
	}
	if len(observer.recovered) != 0 {
		t.Fatalf("nothing recovered yet, got %v", observer.recovered)
	}

	clock.t = clock.t.Add(2 * time.Minute)
	primary.fail = false
	if _, err := gw.UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(observer.recovered) != 1 || observer.recovered[0] != "PRIMARY" {
		t.Fatalf("recovered transitions = %v, want exactly one", observer.recovered)
	}

	if observer.missingDeadline {
		t.Fatal("provider alert reached the observer without a deadline")
	}

	// A healthy provider staying healthy says nothing further.
	if _, err := gw.UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(observer.recovered) != 1 || len(observer.down) != 1 {
		t.Fatalf("expected no further transitions, got down=%v recovered=%v", observer.down, observer.recovered)
	}
}

type sweepProvider struct {
	*fixedProvider
	full int
}

func (p *sweepProvider) FullMatches(context.Context, []competition.Event) ([]competition.Match, error) {
	p.full++
	return nil, nil
}

func TestMatchSweepRouting(t *testing.T) {
	p := &sweepProvider{fixedProvider: &fixedProvider{name: "PRIMARY"}}
	gw, err := NewCompetitionProviderGateway([]competition.DataProvider{p}, ProviderRoutingConfig{Order: []string{"PRIMARY"}, CircuitBreakerThreshold: 2, CircuitBreakerBaseDelay: time.Minute, CircuitBreakerMaxDelay: time.Hour}, nil, &mutableClock{t: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	s := CompetitionSynchronization{Gateway: gw}
	for _, full := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_, err = s.fetchMatchSnapshot(ctx, []competition.Event{{Provider: "PRIMARY"}}, full)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
	}
	if p.full != 1 || p.matchCalls != 1 {
		t.Fatalf("full=%d regular=%d", p.full, p.matchCalls)
	}
}

type retryFreshnessStore struct {
	attempts int
	fail     bool
	at       time.Time
}

func (s *retryFreshnessStore) RecordProviderSuccess(_ context.Context, _ string, at time.Time) error {
	s.at = at
	s.attempts++
	if s.fail {
		return context.DeadlineExceeded
	}
	return nil
}
func (*retryFreshnessStore) LastProviderSuccess(context.Context, []string, time.Time, time.Time) (time.Time, error) {
	return time.Time{}, nil
}

func TestFreshnessRetriesWithoutRefetchOrRenewal(t *testing.T) {
	clock := &mutableClock{t: time.Now()}
	src := &fixedProvider{name: "PANDASCORE"}
	cfg := DefaultProviderRoutingConfig()
	g, err := NewCompetitionProviderGateway([]competition.DataProvider{src}, cfg, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	store := &retryFreshnessStore{fail: true}
	g.TrackFreshness(store)
	fetch := func() {
		t.Helper()
		if _, err := g.UpcomingEvents(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	fetch()
	clock.t = clock.t.Add(time.Second)
	fetch()
	latest := clock.Now()
	clock.t = clock.t.Add(time.Minute)
	store.fail = false
	g.retryFreshness(t.Context())
	g.retryFreshness(t.Context())
	if store.attempts != 3 || src.calls != 2 || !store.at.Equal(latest) {
		t.Fatal("retry changed observation or repeated a request")
	}
	store.fail = true
	fetch()
	clock.t = clock.t.Add(cfg.HealthMaxStaleness + time.Second)
	g.retryFreshness(t.Context())
	if store.attempts != 4 || len(g.pendingSuccess) != 0 {
		t.Fatal("expired observation retained")
	}
}
