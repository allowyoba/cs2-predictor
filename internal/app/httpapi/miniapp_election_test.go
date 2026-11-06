package httpapi

import (
	"context"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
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
	h := electionViewHandler(deps, active)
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
	if stats.calls != 1 {
		t.Fatalf("unauthorized ranking read: %d", stats.calls)
	}
}
