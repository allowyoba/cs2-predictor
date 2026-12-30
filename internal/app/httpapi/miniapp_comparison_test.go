package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type comparisonStub struct {
	stubMiniAppStats
	calls int
}

func (s *comparisonStub) CompareForecasts(_ context.Context, id common.UserID, p scoring.StatsPeriod) (scoring.ComparisonReport, error) {
	s.calls++
	if id.Value != 7 || p.ChatID == nil || p.ChatID.Value != -555 || p.Game != competition.GameCS2 || p.Kind != scoring.PeriodMonth || p.Month != 3 {
		return scoring.ComparisonReport{}, nil
	}
	return scoring.ComparisonReport{Total: scoring.ComparisonGroup{Peers: []scoring.HeadToHead{{Name: "Synthetic", Count: 1}}}}, nil
}

func TestComparisonUsesSignedViewerAndCurrentGroup(t *testing.T) {
	service := &comparisonStub{}
	deps := miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7)
	deps.Stats = service
	roles := &testScheduleMembership{allowed: true}
	handler := comparisonHandler(deps, roles)
	base := "/api/miniapp/v1/me/comparison"
	unsigned := httptest.NewRecorder()
	handler.ServeHTTP(unsigned, httptest.NewRequest(http.MethodGet, base+"?chat=-555", nil))
	if unsigned.Code != 401 || service.calls != 0 {
		t.Fatal("unsigned comparison")
	}
	for _, c := range []struct {
		query       string
		allowed     bool
		code, reads int
	}{
		{"?chat=-555&game=cs2&period=month:2026-03&user_id=9", true, 200, 1},
		{"?chat=-555&game=cs2&period=month:2026-03", false, 200, 0},
		{"?chat=-555&game=unrelated", true, 400, 0},
		{"?chat=-555&period=bad", true, 400, 0},
		{"?chat=7", true, 400, 0},
		{"", true, 400, 0},
	} {
		roles.allowed = c.allowed
		service.calls = 0
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, miniAppRequest(t, base+c.query, signInitData(t, `{"id":7,"first_name":"Demo"}`, time.Now())))
		if response.Code != c.code || service.calls != c.reads {
			t.Fatalf("status %d reads %d", response.Code, service.calls)
		}
		if c.code != 200 {
			continue
		}
		var report scoring.ComparisonReport
		if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil || len(report.Total.Peers) != c.reads || strings.Contains(response.Body.String(), "user_id") || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("comparison leak")
		}
	}
}
