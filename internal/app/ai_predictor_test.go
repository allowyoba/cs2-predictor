package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type aiTestCatalog struct {
	competition.Catalog
	match *competition.Match
}

func (c aiTestCatalog) FindMatch(context.Context, common.MatchID) (*competition.Match, error) {
	return c.match, nil
}
func (c aiTestCatalog) FindEvent(context.Context, common.EventID) (*competition.Event, error) {
	return &competition.Event{Game: competition.GameCS2}, nil
}

type aiTestStore struct {
	aipredictor.Store
	attempts, saved int
	allow           bool
	candidates      []aipredictor.Candidate
}

func (s *aiTestStore) Candidates(context.Context, time.Time) ([]aipredictor.Candidate, error) {
	return s.candidates, nil
}
func (s *aiTestStore) Enroll(context.Context, time.Time) error { return nil }

func (s *aiTestStore) Context(context.Context, competition.Match, time.Time) (json.RawMessage, error) {
	return []byte(`{}`), nil
}
func (s *aiTestStore) BeginAttempt(context.Context, common.MatchID, time.Time) (bool, error) {
	s.attempts++
	return s.allow, nil
}
func (s *aiTestStore) Save(ctx context.Context, _ aipredictor.Input, _ aipredictor.Answer, _ time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.saved++
	return nil
}

type aiTestProvider struct {
	profile       string
	calls         int
	answer        aipredictor.Answer
	afterResponse func()
}

func (p *aiTestProvider) Predict(_ context.Context, in aipredictor.Input) (aipredictor.Answer, error) {
	p.profile = in.Profile
	p.calls++
	if p.afterResponse != nil {
		p.afterResponse()
	}
	return p.answer, nil
}

type unavailableAICatalog struct {
	aiTestProvider
	err error
}

func (p *unavailableAICatalog) Prepare(context.Context) error { return p.err }

func TestAIJobDoesNotClaimMatchesWhenCatalogUnavailable(t *testing.T) {
	id := common.NewMatchID()
	testErr := errors.New("model catalog unavailable")
	store := &aiTestStore{allow: true, candidates: []aipredictor.Candidate{{MatchID: id}}}
	provider := &unavailableAICatalog{err: testErr}
	service := AIPredictor{Store: store, Provider: provider, Clock: common.FixedClock(time.Now())}

	if err := service.dispatch(context.Background()); !errors.Is(err, testErr) || store.attempts != 0 || provider.calls != 0 {
		t.Fatalf("dispatch error=%v, attempts=%d, inference calls=%d", err, store.attempts, provider.calls)
	}
}

func TestAIPredictorRejectsLateAndInvalidRequests(t *testing.T) {
	now := time.Now().UTC()
	start := now.Add(10 * time.Minute)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	base := competition.Match{ID: common.NewMatchID(), Status: competition.MatchNotStarted, ScheduledAt: &start, Format: format, FirstTeam: &competition.Team{ID: common.NewTeamID()}, SecondTeam: &competition.Team{ID: common.NewTeamID()}}
	for _, tc := range []struct {
		name                 string
		status               competition.MatchStatus
		at                   time.Time
		allowed              bool
		cancelAfterResponse  bool
		score                int
		wantCalls, wantSaved int
	}{
		{"valid", competition.MatchNotStarted, now, true, false, 2, 1, 1},
		{"shutdown after response", competition.MatchNotStarted, now, true, true, 2, 1, 1},
		{"already started", competition.MatchRunning, now, true, false, 2, 0, 0},
		{"deadline", competition.MatchNotStarted, start, true, false, 2, 0, 0},
		{"retry exhausted", competition.MatchNotStarted, now, false, false, 2, 0, 0},
		{"invalid score", competition.MatchNotStarted, now, true, false, 9, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			match := base
			match.Status = tc.status
			store := &aiTestStore{allow: tc.allowed}
			provider := &aiTestProvider{answer: aipredictor.Answer{First: tc.score, Second: 1, Reason: "form", Facts: []string{}, Missing: []string{}}}
			service := AIPredictor{Store: store, Catalog: aiTestCatalog{match: &match}, Provider: provider, Clock: common.FixedClock(tc.at), Log: slog.Default()}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelAfterResponse {
				provider.afterResponse = cancel
			}
			_ = service.predict(ctx, ctx, aipredictor.Candidate{MatchID: match.ID}, time.Time{})
			if provider.calls != tc.wantCalls || store.saved != tc.wantSaved {
				t.Fatalf("calls=%d saved=%d", provider.calls, store.saved)
			}
		})
	}
}

func TestForecastPointsForSeriesAndSharedPolls(t *testing.T) {
	for _, tc := range []struct {
		size int
		want []int
	}{
		{1, []int{2, 0}}, {3, []int{3, 1, 0, 0}}, {5, []int{5, 3, 1, 0, 0, 0}},
	} {
		format, _ := competition.NewSeriesFormat(competition.BestOf, tc.size)
		table := forecastPoints(format, []competition.PointsMode{competition.PointsSeries, competition.PointsSeries})
		for j, want := range tc.want {
			if table[0][j] != want {
				t.Fatalf("BO%d column %d: %v", tc.size, j, table)
			}
		}
	}
	f, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	mixed := forecastPoints(f, []competition.PointsMode{competition.PointsSeries, competition.PointsExact})
	if mixed[0][0] != 5 || mixed[0][1] != 1 || mixed[0][2] != 0 {
		t.Fatal(mixed)
	}
}

type deadlineProvider struct {
	aiTestProvider
	until time.Time
}

func (p *deadlineProvider) Predict(ctx context.Context, in aipredictor.Input) (aipredictor.Answer, error) {
	p.until, _ = ctx.Deadline()
	return p.aiTestProvider.Predict(ctx, in)
}

func TestAIRequestWindow(t *testing.T) {
	for _, tc := range []struct {
		name                string
		kickoff, job, claim time.Duration
		want                time.Duration
	}{
		{"slow provider", 10 * time.Minute, 2 * time.Minute, time.Minute, 75 * time.Second},
		{"kickoff", 63 * time.Second, 2 * time.Minute, time.Minute, 62 * time.Second},
		{"short job", 10 * time.Minute, 30 * time.Second, 15 * time.Second, 30 * time.Second},
		{"queue expired", 10 * time.Minute, 10 * time.Second, -time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			start := now.Add(tc.kickoff)
			format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
			match := competition.Match{ID: common.NewMatchID(), Status: competition.MatchNotStarted, ScheduledAt: &start, Format: format, FirstTeam: &competition.Team{ID: common.NewTeamID()}, SecondTeam: &competition.Team{ID: common.NewTeamID()}}
			store := &aiTestStore{allow: true}
			provider := &deadlineProvider{}
			provider.answer = aipredictor.Answer{First: 2, Second: 1, Reason: "form", Facts: []string{}, Missing: []string{}}
			service := AIPredictor{Store: store, Catalog: aiTestCatalog{match: &match}, Provider: provider, Clock: common.FixedClock(now)}
			ctx, cancel := context.WithDeadline(t.Context(), now.Add(tc.job))
			defer cancel()
			prepare, stop := context.WithDeadline(ctx, now.Add(tc.claim))
			defer stop()
			if err := service.predict(ctx, prepare, aipredictor.Candidate{MatchID: match.ID, FastRetry: tc.name == "slow provider"}, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if store.attempts != 0 || provider.calls != 0 || store.saved != 0 {
					t.Fatal("expired job spent quota")
				}
				return
			}
			if (provider.profile == aipredictor.FastRetryProfile) != (tc.name == "slow provider") {
				t.Fatal("incorrect request profile")
			}
			if store.attempts != 1 || provider.calls != 1 || store.saved != 1 || provider.until.Sub(now.Add(tc.want)).Abs() > time.Second {
				t.Fatal("wrong request window or call count")
			}
		})
	}
}

func TestForecastFailureCategories(t *testing.T) {
	for e, code := range map[error]string{
		aipredictor.ErrOutputLimit: "output_limit", aipredictor.ErrChoiceCount: "choice_count", aipredictor.ErrContentFiltered: "content_filtered",
		aipredictor.ErrIncompleteResponse: "incomplete_response", context.DeadlineExceeded: "timeout", errors.New("private-fixture"): "provider_error",
	} {
		if got := forecastFailureCode(t.Context(), e); got != code {
			t.Fatal("wrong failure category", code)
		}
	}
}

type delayedAIStore struct {
	aiTestStore
	delay time.Duration
}

func (s *delayedAIStore) Context(ctx context.Context, m competition.Match, now time.Time) (json.RawMessage, error) {
	time.Sleep(s.delay)
	return s.aiTestStore.Context(ctx, m, now)
}

func TestAIJobReservesFullWindowWhenSafeToWait(t *testing.T) {
	for _, tc := range []struct {
		name                string
		kickoff, job, delay time.Duration
		deferFirst          bool
	}{
		{"queued", 10 * time.Minute, 2 * time.Minute, 60 * time.Second, true},
		{"urgent", 3 * time.Minute, 2 * time.Minute, 60 * time.Second, false},
		{"short job", 10 * time.Minute, 30 * time.Second, 5 * time.Second, false},
		{"normal", 10 * time.Minute, 2 * time.Minute, 10 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now().Add(tc.kickoff)
				format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
				match := competition.Match{ID: common.NewMatchID(), Status: competition.MatchNotStarted, ScheduledAt: &start, Format: format, FirstTeam: &competition.Team{ID: common.NewTeamID()}, SecondTeam: &competition.Team{ID: common.NewTeamID()}}
				store := &delayedAIStore{delay: tc.delay}
				store.allow = true
				store.candidates = []aipredictor.Candidate{{MatchID: match.ID}}
				provider := &deadlineProvider{}
				provider.answer = aipredictor.Answer{First: 2, Second: 1, Reason: "form", Facts: []string{}, Missing: []string{}}
				service := AIPredictor{Store: store, Provider: provider, Catalog: aiTestCatalog{match: &match}, Clock: common.SystemUTCClock(), Log: slog.Default()}
				run := func() {
					ctx, cancel := context.WithTimeout(t.Context(), tc.job)
					defer cancel()
					if err := service.dispatch(ctx); err != nil {
						t.Fatal(err)
					}
				}
				run()
				if tc.deferFirst {
					if store.attempts != 0 || provider.calls != 0 {
						t.Fatal("spent quota with only a partial window")
					}
					time.Sleep(time.Minute)
					store.delay = 0
					run()
					if time.Until(provider.until) != AIForecastTimeout {
						t.Fatal("retry window truncated")
					}
				}
				if store.attempts != 1 || provider.calls != 1 || store.saved != 1 {
					t.Fatal("expected one successful attempt")
				}
			})
		})
	}
}
