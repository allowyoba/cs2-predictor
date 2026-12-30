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

type stubPlayoffBoard struct {
	stubMiniAppStats
	reads    int
	selected common.EventID
}

func (s *stubPlayoffBoard) PlayoffBoard(_ context.Context, scope scoring.PlayoffScope) (scoring.PlayoffBoard, error) {
	s.reads++
	if scope.User.Value != 7 || scope.Chat == nil || scope.Chat.Value != -555 || scope.Game != competition.GameCS2 || scope.Event != s.selected || scope.Now.IsZero() {
		return scoring.PlayoffBoard{}, nil
	}
	zero := 0
	return scoring.PlayoffBoard{
		Selected: s.selected, Events: []scoring.PlayoffEvent{{ID: s.selected, Name: "Cup", Game: scope.Game}},
		Matches: []scoring.PlayoffMatch{{Stage: "Playoffs", Round: competition.PlayoffRound{Code: "semifinal", Slot: 1}, Predicted: &competition.MatchScore{First: 2}, Actual: &competition.MatchScore{Second: 2}, Points: &zero, Corrected: true}},
	}, nil
}

func TestPlayoffScopeAndCurrentMembership(t *testing.T) {
	repo := &stubPlayoffBoard{selected: common.NewEventID()}
	deps := miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7)
	deps.Stats = repo
	roles := &testScheduleMembership{allowed: true}
	handler := playoffsHandler(deps, roles)
	base := "/api/miniapp/v1/me/playoffs?game=cs2&event="
	unsigned := httptest.NewRecorder()
	handler.ServeHTTP(unsigned, httptest.NewRequest(http.MethodGet, base, nil))
	if unsigned.Code != http.StatusUnauthorized {
		t.Fatal("unsigned playoffs")
	}
	event := repo.selected.Value.String()
	for _, tc := range []struct {
		query         string
		member        bool
		status, reads int
	}{
		{event + "&chat=-555&user_id=12", true, 200, 1},
		{event + "&chat=-555", false, 200, 0},
		{event + "&chat=8", true, 200, 0},
		{"invalid", true, 400, 0},
		{event + "&chat=x", true, 400, 0},
	} {
		roles.allowed = tc.member
		repo.reads = 0
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, miniAppRequest(t, base+tc.query, signInitData(t, `{"id":7,"first_name":"Example"}`, time.Now())))
		if response.Code != tc.status || repo.reads != tc.reads {
			t.Fatalf("status %d reads %d", response.Code, repo.reads)
		}
		var body playoffDTO
		if tc.status != 200 {
			continue
		}
		if json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Events) != tc.reads || len(body.Entries) != tc.reads || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("invalid personal response")
		}
		if tc.reads > 0 {
			m := body.Entries[0]
			if m.Round != "semifinal" || m.Slot != 1 || m.Points == nil || *m.Points != 0 || m.Predicted != "2:0" || m.Actual != "0:2" || !m.Corrected || body.Selected != event {
				t.Fatal("incomplete match")
			}
		}
	}
}
