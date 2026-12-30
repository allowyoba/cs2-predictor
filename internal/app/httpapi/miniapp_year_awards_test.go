package httpapi

import (
	"context"
	"cybersport-predictor/internal/domain/election"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type awardsReader struct {
	election.Store
	actor int64
}

func (r *awardsReader) Awards(_ context.Context, userID int64) ([]election.Award, error) {
	r.actor = userID
	return []election.Award{{Year: 2026, ChatTitle: "Chat", ChatID: -1001234567890, PollURL: "https://t.me/c/1234567890/42"}}, nil
}
func TestAnnualAwardsUseSignedActor(t *testing.T) {
	reader := &awardsReader{}
	deps := grantedDeps()
	deps.Elections = reader
	member := &testScheduleMembership{}
	h := yearAwardsHandler(deps, member)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/year-awards?user_id=99", signInitData(t, `{"id":42}`, time.Now()), nil))
	if w.Code != http.StatusOK || reader.actor != 42 {
		t.Fatalf("status=%d actor=%d", w.Code, reader.actor)
	}
	if strings.Contains(w.Body.String(), "poll_url") || !strings.Contains(w.Body.String(), "2026") {
		t.Fatal("award missing or link leaked")
	}
	member.allowed = true
	w = httptest.NewRecorder()
	h.ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/year-awards", signInitData(t, `{"id":42}`, time.Now()), nil))
	if !strings.Contains(w.Body.String(), "poll_url") {
		t.Fatal("link missing for a member")
	}
	reader.actor = 0
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/miniapp/v1/me/year-awards", nil))
	if w.Code != http.StatusUnauthorized || reader.actor != 0 {
		t.Fatal("unsigned request reached awards")
	}
}

func TestAnnualAwardsLimitMembershipChecksToSelectedGroup(t *testing.T) {
	deps := grantedDeps()
	deps.Elections = &awardsReader{}
	member := &testScheduleMembership{allowed: true}
	h := yearAwardsHandler(deps, member)
	for _, tc := range []struct {
		group  string
		status int
		link   bool
	}{{"-10", 200, false}, {"invalid", 400, false}, {"-1001234567890", 200, true}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/year-awards?chat="+tc.group, signInitData(t, `{"id":42}`, time.Now()), nil))
		if w.Code != tc.status || strings.Contains(w.Body.String(), "2026") != tc.link || strings.Contains(w.Body.String(), "poll_url") != tc.link {
			t.Fatal("annual award visible outside the selected chat")
		}
	}
	if member.calls != 1 {
		t.Fatal("checked unrelated groups")
	}
}
