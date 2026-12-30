package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type stubProgress struct {
	stubActive
	reads int
}

func (s *stubProgress) PlayerProgress(_ context.Context, id *common.ChatID, user common.UserID, game competition.GameCode, _ time.Time) (scoring.PlayerProgress, error) {
	s.reads++
	if user.Value != 7 || game != competition.GameCS2 || (id != nil && id.Value != -555) {
		return scoring.PlayerProgress{}, nil
	}
	return scoring.PlayerProgress{Days: []scoring.ProgressDay{{Date: "2026-03-29", Predictions: 4}}}, nil
}

func TestProgressScopeAndMembership(t *testing.T) {
	repo := &stubProgress{}
	roles := &testScheduleMembership{allowed: true}
	handler := progressHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), repo, roles)
	base := "/api/miniapp/v1/me/progress"
	unsigned := httptest.NewRecorder()
	handler.ServeHTTP(unsigned, httptest.NewRequest(http.MethodGet, base, nil))
	if unsigned.Code != http.StatusUnauthorized {
		t.Fatal("unsigned progress")
	}
	for _, test := range []struct {
		query  string
		member bool
		code   int
		read   int
	}{
		{"?chat=-555&game=cs2", true, 200, 1},
		{"?chat=-555&game=cs2", false, 200, 0},
		{"?chat=9&game=cs2", true, 200, 0},
		{"?game=cs2", false, 200, 1},
		{"?chat=x", true, 400, 0},
		{"?game=invalid", true, 400, 0},
	} {
		roles.allowed = test.member
		repo.reads = 0
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, miniAppRequest(t, base+test.query, signInitData(t, `{"id":7,"first_name":"Example"}`, time.Now())))
		if response.Code != test.code || repo.reads != test.read {
			t.Fatalf("unexpected scope read or status %d", response.Code)
		}
		var body scoring.PlayerProgress
		if test.code == 200 && (json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Days) != test.read || response.Header().Get("Cache-Control") != "no-store") {
			t.Fatal("progress data leaked or missing")
		}
	}
}

func TestHistoryRejectsInvalidOrEmptyCalendarDates(t *testing.T) {
	for _, raw := range []string{"2026-02-29", "2026-12-01T00:00:00Z", "0001-01-01", "1"} {
		if _, err := parseHistoryFilter(httptest.NewRequest(http.MethodGet, "/history?day="+raw, nil)); err == nil {
			t.Fatal("invalid day accepted")
		}
	}
	filter, err := parseHistoryFilter(httptest.NewRequest(http.MethodGet, "/history?day=2026-12-22&chat=-555", nil))
	if err != nil || filter.day.Day() != 22 || filter.scope.ChatID == nil {
		t.Fatal("day lost")
	}
}
