package httpapi

import (
	"context"
	"cs2predictor/internal/domain/election"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type awardsReader struct {
	election.Store
	actor int64
}

func (r *awardsReader) Awards(_ context.Context, userID int64) ([]election.Award, error) {
	r.actor = userID
	return []election.Award{{Year: 2026, ChatTitle: "Chat"}}, nil
}
func TestAnnualAwardsUseSignedActor(t *testing.T) {
	reader := &awardsReader{}
	deps := grantedDeps()
	deps.Elections = reader
	h := yearAwardsHandler(deps)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/year-awards?user_id=99", signInitData(t, `{"id":42}`, time.Now()), nil))
	if w.Code != http.StatusOK || reader.actor != 42 {
		t.Fatalf("status=%d actor=%d", w.Code, reader.actor)
	}
	reader.actor = 0
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/miniapp/v1/me/year-awards", nil))
	if w.Code != http.StatusUnauthorized || reader.actor != 0 {
		t.Fatal("unsigned request reached awards")
	}
}
