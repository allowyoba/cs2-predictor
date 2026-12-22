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
		{"team search", signInitData(t, `{"id":42,"first_name":"Member"}`, time.Now()), common.MenuAction{Callback: "team:home:-fg:0", Search: "Alpha"}, http.StatusOK, 1},
		{"unexpected search", signInitData(t, `{"id":42}`, time.Now()), common.MenuAction{Callback: "team:add:-fg:0", Search: "Alpha"}, http.StatusBadRequest, 0},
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

func TestMiniAppAdminLandingUsesVerifiedIdentityAndHidesDeniedMenu(t *testing.T) {
	token := signInitData(t, `{"id":42}`, time.Now())
	for _, tc := range []struct {
		name, token string
		err         error
		status      int
		visible     bool
	}{
		{"unsigned", "", nil, http.StatusUnauthorized, false},
		{"manager", token, nil, http.StatusOK, true},
		{"no role", token, chat.ErrAccessDenied, http.StatusOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			menu := &recordingMenu{err: tc.err}
			w := httptest.NewRecorder()
			adminMenuHandler(grantedDeps(), menu).ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/admin?user_id=99&callback=hub:system", tc.token, nil))
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
			if tc.token == "" {
				if menu.calls != 0 {
					t.Fatal("unsigned request reached the menu")
				}
				return
			}
			var view common.MenuView
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			if (len(view.Messages) > 0) != tc.visible || menu.actor.Value != 42 || menu.action.Callback != "hub:admin" {
				t.Fatalf("unexpected landing: actor=%v action=%+v body=%s", menu.actor, menu.action, w.Body)
			}
		})
	}
}

func TestDuelLandingBindsSignedIdentityAndNeverReplaysActions(t *testing.T) {
	token := signInitData(t, `{"id":42}`, time.Now())
	for _, tc := range []struct {
		query, token, callback string
		status                 int
	}{
		{"", "", "", http.StatusUnauthorized},
		{"?callback=duel:accept:user&user_id=72", token, "duel:home", http.StatusOK},
		{"?chat=-556", token, "duel:home:-fg:0", http.StatusOK},
		{"?chat=20", token, "", http.StatusBadRequest},
		{"?chat=wrong", token, "", http.StatusBadRequest},
	} {
		m := &recordingMenu{}
		w := httptest.NewRecorder()
		menuLanding(grantedDeps(), m, "duel:home").ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/duels"+tc.query, tc.token, nil))
		if w.Code != tc.status || m.action.Callback != tc.callback || (m.calls != 0 && m.actor.Value != 42) {
			t.Fatalf("invalid duel entry, status %d", w.Code)
		}
	}
}
