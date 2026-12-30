package httpapi

import (
	"context"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type annualStats struct {
	scoring.Repository
	calls int
}

func (s *annualStats) Leaderboard(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	s.calls++
	return []scoring.UserStanding{{UserID: common.UserID{Value: 42}, DisplayName: "Member", Predictions: 50, Tournaments: 3}}, nil
}

type annualBallots struct{ election.Store }

func (annualBallots) Find(context.Context, int64, int, int) (*election.Ballot, error) {
	return nil, nil
}
func TestAnnualScreenRequiresParticipationInRequestedChat(t *testing.T) {
	stats := &annualStats{}
	deps := grantedDeps()
	deps.YearRanking = stats
	deps.Elections = annualBallots{}
	active := &stubActive{standings: []scoring.UserChatStanding{{ChatID: common.ChatID{Value: -100}, ChatTitle: "Own chat"}}}
	member := &testScheduleMembership{allowed: true}
	h := electionViewHandler(deps, active, member)
	token := signInitData(t, `{"id":42}`, time.Now())
	for _, tc := range []struct {
		chat   string
		status int
	}{{"-100", 200}, {"-200", 403}, {"42", 400}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/year-election?chat="+tc.chat, token, nil))
		if w.Code != tc.status {
			t.Fatalf("chat %s: %d %s", tc.chat, w.Code, w.Body)
		}
	}
	member.allowed = false
	w := httptest.NewRecorder()
	h.ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/year-election?chat=-100", token, nil))
	if w.Code != http.StatusForbidden {
		t.Fatal("departed participant can read election")
	}
	if stats.calls != 1 {
		t.Fatalf("unauthorized ranking read: %d", stats.calls)
	}
}

func TestElectionShowsCountsOnlyAfterConfirmedClosure(t *testing.T) {
	now := time.Now()
	winner := int64(42)
	ballot := election.Ballot{PollID: "fixture", Deadline: now.Add(-time.Second), Counts: []int{1, 2, 3}, WinnerID: &winner}
	v := applyBallotView(electionViewDTO{}, ballot, now)
	if len(v.Counts) > 0 || v.WinnerID != nil {
		t.Fatal("interim tally exposed after estimated deadline")
	}
	ballot.Closed = true
	v = applyBallotView(electionViewDTO{}, ballot, now)
	if len(v.Counts) != 3 || v.WinnerID != nil {
		t.Fatal("unconfirmed winner or missing total")
	}
	ballot.Finished = true
	v = applyBallotView(electionViewDTO{}, ballot, now)
	if v.WinnerID == nil || *v.WinnerID != winner {
		t.Fatal("confirmed winner missing")
	}
}

func TestYearPreparedIsNotClosing(t *testing.T) {
	now := time.Now()
	winner := int64(1)
	b := election.Ballot{Round: 2, Deadline: now.Add(-time.Minute), Counts: []int{9, 0}, WinnerID: &winner}
	assertState := func(stage string, deadline bool) {
		t.Helper()
		got := applyBallotView(electionViewDTO{}, b, now)
		if got.Stage != stage || (got.Deadline != nil) != deadline || len(got.Counts) != 0 || got.WinnerID != nil {
			t.Errorf("expected %s, got %s or leaked unverified data", stage, got.Stage)
		}
	}
	assertState("prepared", false)
	b.PollID = "runoff"
	assertState("closing", false)
	b.Deadline = now.Add(time.Hour)
	assertState("runoff", true)
	b.Finished = true
	assertState("closing", false)
}

type januaryRunoff struct {
	election.Store
}

func (januaryRunoff) Find(_ context.Context, id int64, year, round int) (*election.Ballot, error) {
	if id != -100 || year != 2026 || round != 2 {
		return nil, nil
	}
	return &election.Ballot{ChatID: id, Year: year, Round: round, PollID: "final", Deadline: time.Date(2027, 1, 6, 12, 0, 0, 0, time.UTC)}, nil
}

func TestJanuaryShowsPreviousYearElectionUnlessYearSelected(t *testing.T) {
	deps := grantedDeps()
	deps.Clock = common.FixedClock(time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC))
	deps.Elections = januaryRunoff{}
	deps.YearRanking = &annualStats{}
	for _, tc := range []struct {
		query string
		year  int
		stage string
	}{{"", 2026, "runoff"}, {"?year=2027", 2027, "qualifying"}, {"?year=2026", 2026, "runoff"}} {
		r := httptest.NewRequest(http.MethodGet, "/test"+tc.query, nil)
		year, _ := electionYear(r.URL.Query().Get("year"), deps.Clock.Now().Year())
		v, err := loadElectionView(r, deps, common.UserID{Value: 42}, common.ChatID{Value: -100}, "Sample", year)
		if err != nil || v.Stage != tc.stage || v.Year != tc.year {
			t.Errorf("stage %s, year %d, err %v", v.Stage, v.Year, err)
		}
	}
}
