package httpapi

import (
	"context"
	"slices"
	"testing"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type dashboardScopeReader struct {
	MiniAppStats
	rail  []scoring.UserPrediction
	calls []competition.GameCode
}

func (r *dashboardScopeReader) ScopedUserPredictions(_ context.Context, _ common.UserID, game competition.GameCode, _ *common.ChatID, _ int) ([]scoring.UserPrediction, error) {
	r.calls = append(r.calls, game)
	if game == "" {
		return r.rail, nil
	}
	return []scoring.UserPrediction{{Game: game}}, nil
}

func TestDashboardReusesOnlyCompleteHistory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rail  []scoring.UserPrediction
		calls []competition.GameCode
	}{
		{
			name:  "complete",
			rail:  []scoring.UserPrediction{{Game: competition.GameCS2}, {Game: competition.GameDota2}},
			calls: []competition.GameCode{""},
		},
		{
			name:  "at limit",
			rail:  make([]scoring.UserPrediction, scoring.InsightsMaxPredictions),
			calls: []competition.GameCode{"", competition.GameDota2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &dashboardScopeReader{rail: tc.rail}
			rail, scoped, err := loadDashboardPredictions(context.Background(), reader, common.UserID{Value: 1}, scope{Game: competition.GameDota2})
			if err != nil || len(rail) != len(tc.rail) || len(scoped) != 1 || scoped[0].Game != competition.GameDota2 {
				t.Fatalf("rail length = %d, scoped = %+v, error = %v", len(rail), scoped, err)
			}
			if !slices.Equal(reader.calls, tc.calls) {
				t.Fatalf("scoped reads = %v, want %v", reader.calls, tc.calls)
			}
		})
	}
}
