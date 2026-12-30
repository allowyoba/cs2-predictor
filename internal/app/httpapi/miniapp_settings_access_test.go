package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type liveSettingsAuth struct {
	mu          sync.Mutex
	allowed     int64
	calls       map[int64]int
	inWrite     bool
	unavailable bool
}

func (a *liveSettingsAuth) HasPermission(_ context.Context, id common.ChatID, user common.UserID, p chat.Permission) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inWrite || user.Value != 42 || p != chat.PermissionManageGroupSettings || id.Value >= 0 || a.unavailable {
		return false, errors.New("unexpected or unavailable role check")
	}
	a.calls[id.Value]++
	return id.Value == a.allowed, nil
}

func TestSettingsListsOnlyCurrentGrantsOnEveryReadAndWrite(t *testing.T) {
	store := newStubSettings()
	for _, id := range []int64{-1, -2, -3, 42} {
		store.managed = append(store.managed, chat.Settings{ChatID: common.ChatID{Value: id}, Title: "Group " + common.ChatID{Value: id}.String(), Active: id != -3})
	}
	auth := &liveSettingsAuth{allowed: -2, calls: map[int64]int{}}
	deps := grantedDeps()
	deps.RunTx = func(ctx context.Context, write func(context.Context) error) error {
		auth.inWrite = true
		defer func() { auth.inWrite = false }()
		return write(ctx)
	}
	switches := &settingsSummarySwitchboard{}
	token := signInitData(t, `{"id":42}`, time.Now())
	get := settingsHandler(deps, store, switches, auth)
	patch := patchSettingsHandler(deps, store, switches, auth)
	for i, tc := range []struct {
		view, method string
		allowed      int64
		reads        int
	}{
		{"?view=summary", http.MethodGet, -2, 0},
		{"", http.MethodGet, -1, 1},
		{"", http.MethodPatch, -2, 1},
		{"?view=summary", http.MethodGet, 0, 0},
		{"", http.MethodGet, 0, 0},
		{"", http.MethodPatch, 0, 0},
	} {
		auth.allowed = tc.allowed
		switches.chatReads = 0
		h := get
		if tc.method == http.MethodPatch {
			h = patch
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, settingsRequest(t, tc.method, "/api/miniapp/v1/me/settings"+tc.view, token, map[string]string{"timezone": "UTC"}))
		var body settingsDTO
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("request %d failed with status %d", i, w.Code)
		}
		if tc.allowed == 0 && len(body.Chats) != 0 || tc.allowed != 0 && (len(body.Chats) != 1 || body.Chats[0].ID != tc.allowed) {
			t.Fatalf("request %d exposed stale groups", i)
		}
		if switches.chatReads != tc.reads || len(auth.calls) != 2 || auth.calls[-1] != i+1 || auth.calls[-2] != i+1 {
			t.Fatalf("request %d performed unexpected checks or loaded denied settings", i)
		}
	}
	auth.unavailable = true
	for method, h := range map[string]http.Handler{http.MethodGet: get, http.MethodPatch: patch} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, settingsRequest(t, method, "/api/miniapp/v1/me/settings", token, map[string]string{"timezone": "Europe/London"}))
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "Group") || store.zone == nil || *store.zone != "UTC" {
			t.Fatal("permission check failure disclosed data or changed settings")
		}
	}
}

func TestPersonalSettingsReadSkipsGroups(t *testing.T) {
	store := personalOnlySettingsStore{newStubSettings()}
	w := httptest.NewRecorder()
	h := settingsHandler(grantedDeps(), store, &fakeSwitchboard{}, &liveSettingsAuth{unavailable: true})
	h.ServeHTTP(w, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/settings?view=personal", signInitData(t, `{"id":42}`, time.Now()), nil))
	var body personalSettingsDTO
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Locale == "" || len(body.Notify) == 0 || strings.Contains(w.Body.String(), "\"chats\"") {
		t.Fatal("personal read must not depend on managed groups")
	}
}

func TestChatSettingsRejectsInactiveAndNonGroupIDs(t *testing.T) {
	store := newStubSettings()
	auth := &stubAuthz{allow: true}
	token := signInitData(t, `{"id":42}`, time.Now())
	switchboard := &settingsSummarySwitchboard{}
	for _, tc := range []struct {
		id   int64
		want int
	}{{0, 400}, {42, 400}, {-1, 404}} {
		id := common.ChatID{Value: tc.id}
		store.settings[id.Value] = chat.Settings{ChatID: id, Active: false}
		for method, h := range map[string]http.Handler{http.MethodGet: getChatSettingsHandler(grantedDeps(), store, switchboard, auth), http.MethodPatch: patchChatSettingsHandler(grantedDeps(), store, switchboard, auth)} {
			req := settingsRequest(t, method, "/api/miniapp/v1/chats/"+id.String()+"/settings", token, map[string]bool{"prefer_hltv_flags": true})
			req.SetPathValue("id", id.String())
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.want || store.settings[tc.id].PreferHLTVFlags || switchboard.chatReads != 0 {
				t.Fatalf("%s status=%d, wanted %d and no reads or writes", method, w.Code, tc.want)
			}
		}
	}
}

type lostSettingsAccess struct{ err error }

func (a lostSettingsAccess) HasPermission(context.Context, common.ChatID, common.UserID, chat.Permission) (bool, error) {
	return false, a.err
}

func TestGroupAccessDeniedIsNotAnOutage(t *testing.T) {
	store := newStubSettings()
	id := common.ChatID{Value: -1}
	store.settings[-1] = chat.Settings{ChatID: id, Active: true}
	token := signInitData(t, `{"id":42}`, time.Now())
	for _, tc := range []struct {
		err    error
		status int
	}{{chat.ErrAccessDenied, http.StatusForbidden}, {errors.New("temporary"), http.StatusInternalServerError}} {
		auth := lostSettingsAccess{err: tc.err}
		for method, h := range map[string]http.Handler{http.MethodGet: getChatSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, auth), http.MethodPatch: patchChatSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, auth)} {
			req := settingsRequest(t, method, "/api/miniapp/v1/chats/-1/settings", token, map[string]bool{"prefer_hltv_flags": true})
			req.SetPathValue("id", "-1")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status || store.settings[-1].PreferHLTVFlags {
				t.Errorf("unexpected %s response: %d", method, w.Code)
			}
		}
	}
}

type setupSettingsAuth struct {
	MiniAppAuthorizer
	decision chat.PermissionDecision
	checks   int
}

func (a *setupSettingsAuth) CheckPermission(_ context.Context, id common.ChatID, user common.UserID, perm chat.Permission) (chat.PermissionDecision, error) {
	if id.Value != -1 || user.Value != 42 || perm != chat.PermissionManageGroupSettings {
		return chat.PermissionDecision{}, errors.New("invalid request scope")
	}
	a.checks++
	return a.decision, nil
}

func TestSetupEntryUsesCurrentAdminGrantOnEveryReadAndWrite(t *testing.T) {
	store := newStubSettings()
	store.settings[-1] = chat.Settings{ChatID: common.ChatID{Value: -1}, Active: true, Locale: common.LocaleEN, Timezone: "UTC"}
	token := signInitData(t, `{"id":42}`, time.Now())
	auth := &setupSettingsAuth{}
	for _, admin := range []bool{true, false} {
		auth.decision = chat.PermissionDecision{Allowed: true, TelegramAdmin: admin}
		for method, handler := range map[string]http.Handler{http.MethodGet: getChatSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, auth), http.MethodPatch: patchChatSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, auth)} {
			req := settingsRequest(t, method, "/api/miniapp/v1/chats/-1/settings", token, map[string]bool{"prefer_hltv_flags": true})
			req.SetPathValue("id", "-1")
			w := httptest.NewRecorder()
			before := auth.checks
			handler.ServeHTTP(w, req)
			var body chatSettingsDTO
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.CanStartSetup != admin || !body.CanManage || auth.checks != before+1 {
				t.Errorf("%s unexpected setup permissions or request count", method)
			}
		}
	}
}
