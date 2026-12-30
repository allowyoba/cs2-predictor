package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type stubPlayoffChoice struct {
	stubMiniAppStats
	writes int
	reject bool
	event  common.EventID
}

func (s *stubPlayoffChoice) SavePlayoffPick(_ context.Context, scope scoring.PlayoffScope, c scoring.PlayoffChoice) error {
	s.writes++
	if scope.User.Value != 7 || scope.Event != s.event || scope.Chat == nil || scope.Chat.Value != -555 || scope.Now.IsZero() || c.Winner == c.Other || c.Key != "preview" || s.reject {
		return scoring.ErrPlayoffChanged
	}
	return nil
}

func TestPlayoffPickChecksBodyIdentityAndMembership(t *testing.T) {
	repo := &stubPlayoffChoice{event: common.NewEventID()}
	deps := miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7)
	deps.Stats = repo
	roles := &testScheduleMembership{allowed: true}
	handler := playoffPickHandler(deps, roles)
	base := "/api/miniapp/v1/me/playoffs/pick?chat=-555"
	url := base + "&event=" + repo.event.Value.String()
	a, b := common.NewTeamID(), common.NewTeamID()
	pick := fmt.Sprintf(`{"winner":"%s","other":"%s","key":"preview"}`, a.Value, b.Value)
	signed := signInitData(t, `{"id":7,"first_name":"Example"}`, time.Now())
	for _, tc := range []struct {
		url, body, auth string
		member, reject  bool
		code, writes    int
	}{
		{url, pick, signed, true, false, 200, 1},
		{url, pick, signed, true, true, 409, 1},
		{url, pick, signed, false, false, 403, 0},
		{url, pick, "", true, false, 401, 0},
		{base, pick, signed, true, false, 400, 0},
		{url, pick + "{}", signed, true, false, 400, 0},
		{url, strings.Replace(pick, b.Value.String(), a.Value.String(), 1), signed, true, false, 400, 0},
		{url, strings.Replace(pick, "{", `{"user_id":8,`, 1), signed, true, false, 400, 0},
		{url, strings.Repeat(" ", 1024) + pick, signed, true, false, 400, 0},
	} {
		repo.writes, repo.reject = 0, tc.reject
		roles.allowed = tc.member
		request := miniAppRequest(t, tc.url, tc.auth)
		request.Method = http.MethodPost
		request.Body = io.NopCloser(strings.NewReader(tc.body))
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, request)
		if rw.Code != tc.code || repo.writes != tc.writes || rw.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d writes %d", rw.Code, repo.writes)
		}
	}
}
