package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

type recordingMenu struct {
	actor  common.UserID
	calls  int
	action common.MenuAction
	err    error
}

func (m *recordingMenu) Menu(_ context.Context, user common.UserID, _ common.LocaleCode, action common.MenuAction) (common.MenuView, error) {
	m.actor = user
	m.action = action
	m.calls++
	return common.MenuView{Messages: []json.RawMessage{json.RawMessage(`{"text":"menu"}`)}}, m.err
}
func TestMiniAppMenuRequiresSignedUserAndCannotChooseAnActor(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		body        any
		status      int
		calls       int
	}{
		{"unsigned", "", common.MenuAction{}, http.StatusUnauthorized, 0},
		{"signed", signInitData(t, `{"id":42,"first_name":"Member"}`, time.Now()), common.MenuAction{Callback: "pstats:settings"}, http.StatusOK, 1},
		{"forged profile", signInitData(t, `{"id":42,"first_name":"Member"}`, time.Now()), map[string]any{"ActorName": "Forged", "callback": "odds:mine"}, http.StatusBadRequest, 0},
		{"forged actor", signInitData(t, `{"id":42,"first_name":"Member"}`, time.Now()), map[string]any{"user_id": 99, "callback": "pstats:settings"}, http.StatusBadRequest, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			menu := &recordingMenu{}
			h := menuHandler(grantedDeps(), menu)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, settingsRequest(t, http.MethodPost, "/api/miniapp/v1/me/menu", tc.token, tc.body))
			if w.Code != tc.status || menu.calls != tc.calls {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, menu.calls, w.Body)
			}
			if menu.calls > 0 && menu.action.ActorName != "Member" {
				t.Fatalf("verified profile missing: %+v", menu.action)
			}
			if menu.calls > 0 && menu.actor.Value != 42 {
				t.Fatalf("actor=%v", menu.actor)
			}
		})
	}
}
func TestMiniAppMenuReportsPermissionRevocation(t *testing.T) {
	menu := &recordingMenu{err: chat.ErrAccessDenied}
	h := menuHandler(grantedDeps(), menu)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, settingsRequest(t, http.MethodPost, "/api/miniapp/v1/me/menu", signInitData(t, `{"id":42}`, time.Now()), common.MenuAction{Callback: "menu:settings"}))
	if w.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
}
