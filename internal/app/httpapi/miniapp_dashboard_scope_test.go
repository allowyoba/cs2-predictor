package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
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

type dashboardSummaryReader struct {
	*stubMiniAppStats
	period scoring.StatsPeriod
}

func (r *dashboardSummaryReader) UserStats(context.Context, common.UserID, scoring.StatsPeriod) (*scoring.UserStanding, error) {
	return nil, errors.New("full standing should not be read by the dashboard")
}

func (r *dashboardSummaryReader) UserStatsSummary(_ context.Context, _ common.UserID, period scoring.StatsPeriod) (*scoring.UserStanding, error) {
	r.period = period
	return &scoring.UserStanding{Predictions: 2, CorrectPredictions: 1, Points: 3}, nil
}

func TestDashboardReadsOnlyScopedSummaryForHeadline(t *testing.T) {
	stats := &stubMiniAppStats{}
	deps := miniAppTestDeps(&stubAccess{}, stats, 7)
	reader := &dashboardSummaryReader{stubMiniAppStats: stats}
	deps.Stats = reader
	handler := dashboardHandler(deps, nil)
	recorder := httptest.NewRecorder()
	initData := signInitData(t, `{"id":7,"first_name":"Root"}`, time.Now())
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/dashboard?game=CS2&chat=-42", initData))

	var body dashboardDTO
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("want dashboard summary, got %d: %s (%v)", recorder.Code, recorder.Body, err)
	}
	if body.Summary.Accuracy != 50 || body.Summary.Points != 3 ||
		reader.period.Game != competition.GameCS2 || reader.period.ChatID == nil || reader.period.ChatID.Value != -42 {
		t.Fatalf("unexpected summary %+v for period %+v", body.Summary, reader.period)
	}
}
