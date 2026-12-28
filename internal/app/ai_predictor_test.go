package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"cs2predictor/internal/domain/aipredictor"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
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
	calls         int
	answer        aipredictor.Answer
	afterResponse func()
}

func (p *aiTestProvider) Predict(_ context.Context, in aipredictor.Input) (aipredictor.Answer, error) {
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
			_ = service.predict(ctx, match.ID)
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
