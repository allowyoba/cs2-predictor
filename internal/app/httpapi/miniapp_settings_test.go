package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type stubSettings struct {
	settings map[int64]chat.Settings
	managed  []chat.Settings
	locale   *common.LocaleCode
	zone     *string
	zoneErr  error
	nickname *string
	games    map[int64][]competition.GameCode
	auto     map[[2]string]bool
}

func newStubSettings() *stubSettings {
	return &stubSettings{
		settings: map[int64]chat.Settings{},
		games:    map[int64][]competition.GameCode{},
		auto:     map[[2]string]bool{},
	}
}

func (s *stubSettings) Find(_ context.Context, chatID common.ChatID) (*chat.Settings, error) {
	found, ok := s.settings[chatID.Value]
	if !ok {
		return nil, nil
	}
	return &found, nil
}

func (s *stubSettings) Save(_ context.Context, settings chat.Settings) (chat.Settings, error) {
	s.settings[settings.ChatID.Value] = settings
	return settings, nil
}

func (s *stubSettings) ManagedChatSummaries(ctx context.Context, userID common.UserID) ([]chat.ManagedChatSummary, error) {
	settings, err := s.ManagedChats(ctx, userID)
	if err != nil {
		return nil, err
	}
	summaries := make([]chat.ManagedChatSummary, 0, len(settings))
	for _, group := range settings {
		if !group.Active {
			continue
		}
		summaries = append(summaries, chat.ManagedChatSummary{ChatID: group.ChatID, Title: group.Title})
	}
	return summaries, nil
}

func (s *stubSettings) ManagedChats(context.Context, common.UserID) ([]chat.Settings, error) {
	return s.managed, nil
}

func (s *stubSettings) SetEnabledGames(_ context.Context, chatID common.ChatID, games []competition.GameCode) error {
	s.games[chatID.Value] = games
	return nil
}

func (s *stubSettings) SetAutoSubscribeGame(_ context.Context, chatID common.ChatID, game competition.GameCode, on bool) error {
	s.auto[[2]string{chatID.String(), string(game)}] = on
	return nil
}

func (s *stubSettings) UserLocale(context.Context, common.UserID) (*common.LocaleCode, error) {
	return s.locale, nil
}

func (s *stubSettings) SetUserLocale(_ context.Context, _ common.UserID, locale common.LocaleCode) error {
	s.locale = &locale
	return nil
}

func (s *stubSettings) UserTimezone(context.Context, common.UserID) (*string, error) {
	return s.zone, s.zoneErr
}

func (s *stubSettings) SetUserTimezone(_ context.Context, _ common.UserID, zone string) error {
	s.zone = &zone
	return nil
}

func (s *stubSettings) Nickname(context.Context, common.UserID) (*string, error) {
	return s.nickname, nil
}

func (s *stubSettings) SetNickname(_ context.Context, _ common.UserID, name string) error {
	s.nickname = &name
	return nil
}

type stubAuthz struct {
	allow  bool
	asked  common.ChatID
	askedP chat.Permission
}

func (a *stubAuthz) HasPermission(_ context.Context, chatID common.ChatID, _ common.UserID, p chat.Permission) (bool, error) {
	a.asked, a.askedP = chatID, p
	return a.allow, nil
}

func settingsRequest(t *testing.T, method, path, initData string, body any) *http.Request {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if initData != "" {
		req.Header.Set("Authorization", "tma "+initData)
	}
	return req
}

func grantedDeps() MiniAppDeps {
	return miniAppTestDeps(&stubAccess{access: map[int64]chat.MiniAppStatus{42: chat.MiniAppGranted}}, &stubMiniAppStats{})
}

// A person's own settings and a chat's are two different things with two
// different owners, and the payload keeps them apart — which is what stops
// somebody muting a chat when they meant to mute themselves.
func TestReadSettingsRejectsIncompletePersonalData(t *testing.T) {
	failure := errors.New("settings read failed")
	store := newStubSettings()
	store.zoneErr = failure
	userID := common.UserID{Value: 1}
	if _, err := readSettings(t.Context(), store, nil, userID, common.LocaleEN, nil); !errors.Is(err, failure) {
		t.Fatalf("timezone read error = %v, want %v", err, failure)
	}
	store.zoneErr = nil
	if _, err := readSettings(t.Context(), store, &fakeSwitchboard{readErr: failure}, userID, common.LocaleEN, nil); !errors.Is(err, failure) {
		t.Fatalf("notification read error = %v, want %v", err, failure)
	}
}

type settingsSummarySwitchboard struct {
	fakeSwitchboard
	chatReads int
}

func (s *settingsSummarySwitchboard) NotifySettings(ctx context.Context, scope common.NotifyScope, id int64) (map[string]bool, error) {
	if scope == common.ScopeChat {
		s.chatReads++
	}
	return s.fakeSwitchboard.NotifySettings(ctx, scope, id)
}

type personalOnlySettingsStore struct {
	*stubSettings
}

func (s personalOnlySettingsStore) ManagedChats(context.Context, common.UserID) ([]chat.Settings, error) {
	return nil, errors.New("personal save must not read group settings")
}

func (s personalOnlySettingsStore) ManagedChatSummaries(context.Context, common.UserID) ([]chat.ManagedChatSummary, error) {
	return nil, errors.New("personal save must not read group summaries")
}

func TestMiniappPatchPersonalSettingsSkipsGroups(t *testing.T) {
	store := personalOnlySettingsStore{newStubSettings()}
	handler := patchSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/me/settings?view=personal",
		signInitData(t, `{"id":42,"first_name":"Tester"}`, time.Now()),
		map[string]string{"timezone": "Europe/Moscow", "locale": "EN"}))

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body)
	}
	var body personalSettingsDTO
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Timezone != "Europe/Moscow" || response.Header().Get("Content-Language") != "en" || store.zone == nil || *store.zone != body.Timezone {
		t.Fatalf("unexpected personal save response: %s, headers: %v", response.Body, response.Header())
	}
}

func TestMiniappSettingsSummarySkipsGroupDetails(t *testing.T) {
	store := newStubSettings()
	store.managed = []chat.Settings{{ChatID: common.ChatID{Value: -100}, Active: true, Title: "Managed group"}}
	switches := &settingsSummarySwitchboard{}
	handler := settingsHandler(grantedDeps(), store, switches, &stubAuthz{allow: true})

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/settings?view=summary",
		signInitData(t, `{"id":42,"first_name":"Tester"}`, time.Now()), nil))

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body)
	}
	var body settingsSummary
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Chats) != 1 || body.Chats[0] != (chatSettingsSummary{ID: -100, Title: "Managed group"}) {
		t.Fatalf("group summaries = %+v", body.Chats)
	}
	if switches.chatReads != 0 || len(body.Personal.Notify) != len(common.PersonalNotificationKinds) {
		t.Fatalf("read %d group settings and returned %d personal switches", switches.chatReads, len(body.Personal.Notify))
	}
}

func TestMiniappSettings_SeparatesWhatIsYoursFromWhatIsTheChats(t *testing.T) {
	store := newStubSettings()
	quietFrom, quietTo := 60, 480
	store.managed = []chat.Settings{{
		ChatID: common.ChatID{Value: -100}, Title: "Group", Active: true, Locale: common.LocaleRU,
		Timezone: chat.DefaultTimezone, EnabledGames: []competition.GameCode{competition.GameCS2},
		QuietFromMinute: &quietFrom, QuietToMinute: &quietTo,
	}}
	switches := &fakeSwitchboard{}
	handler := settingsHandler(grantedDeps(), store, switches, &stubAuthz{allow: true})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/settings",
		signInitData(t, `{"id":42,"first_name":"Аня"}`, time.Now()), nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body)
	}
	var body settingsDTO
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Personal.Notify) != len(common.PersonalNotificationKinds) {
		t.Fatalf("personal switches = %d, want the whole catalogue so anything off can be turned on", len(body.Personal.Notify))
	}
	for _, entry := range body.Personal.Notify {
		if entry.On {
			t.Fatalf("%s is on for somebody who never asked", entry.Kind)
		}
	}
	if len(body.Chats) != 1 || body.Chats[0].ID != -100 {
		t.Fatalf("chats = %+v, want the one this person manages", body.Chats)
	}
	if body.Chats[0].QuietFrom != 60 || body.Chats[0].QuietTo != 480 {
		t.Fatalf("quiet hours = %d..%d, want them carried across", body.Chats[0].QuietFrom, body.Chats[0].QuietTo)
	}
	// The whole catalogue, not only what is on: a list that hides what is
	// off can't be used to turn anything on.
	if len(body.Chats[0].Games) != len(competition.Games) {
		t.Fatalf("games = %+v, want every game with a flag", body.Chats[0].Games)
	}
}

// Rights are re-checked on the write, never carried over from whatever the
// list said when the screen was opened: they can be taken away while
// somebody has the app in front of them.
func TestMiniappSettings_RefusesAChatThisPersonDoesNotManage(t *testing.T) {
	store := newStubSettings()
	store.settings[-100] = chat.Settings{ChatID: common.ChatID{Value: -100}, Locale: common.LocaleRU}
	authz := &stubAuthz{allow: false}
	handler := patchChatSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, authz)

	mux := http.NewServeMux()
	mux.Handle("PATCH /api/miniapp/v1/chats/{id}/settings", handler)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/chats/-100/settings",
		signInitData(t, `{"id":42,"first_name":"Аня"}`, time.Now()), map[string]any{"top_tier_only": true}))

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
	if authz.askedP != chat.PermissionManageGroupSettings {
		t.Fatalf("checked %q, want the settings permission", authz.askedP)
	}
	if settings := store.settings[-100]; settings.DefaultTopTierOnly {
		t.Fatal("the refused write was applied anyway")
	}
}

// A patch says what changed and stays silent about the rest, so two
// screens open at once can't overwrite each other's untouched fields.
func TestMiniappSettings_PatchTouchesOnlyWhatItNames(t *testing.T) {
	store := newStubSettings()
	store.settings[-100] = chat.Settings{
		ChatID: common.ChatID{Value: -100}, Title: "Group", Active: true, Locale: common.LocaleRU,
		Timezone: chat.DefaultTimezone, DefaultTopTierOnly: true,
	}
	handler := patchChatSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, &stubAuthz{allow: true})

	mux := http.NewServeMux()
	mux.Handle("PATCH /api/miniapp/v1/chats/{id}/settings", handler)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/chats/-100/settings",
		signInitData(t, `{"id":42,"first_name":"Аня"}`, time.Now()), map[string]any{
			"quiet_from": 0, "quiet_to": 420, "prefer_hltv_flags": true, "points_mode": "series", "quiet_silent": true, "exact_tiebreak": true, "event_table_mode": 2, "notification_mode": 3,
		}))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body)
	}
	saved := store.settings[-100]
	if !saved.QuietHoursSet() || *saved.QuietFromMinute != 0 || *saved.QuietToMinute != 420 {
		t.Fatal("patch lost the midnight window")
	}
	if !saved.PreferHLTVFlags || !saved.QuietSilent || !saved.ExactTiebreak || saved.EventTableMode != chat.EventTableTopFive || saved.NotificationMode != chat.NotifyMinimal || saved.PointsMode != competition.PointsSeries {
		t.Fatal("the named field was not saved")
	}
	if !saved.DefaultTopTierOnly || saved.Timezone != chat.DefaultTimezone {
		t.Fatalf("an unnamed field was overwritten: %+v", saved)
	}
}

// A value the server doesn't recognise is refused, never stored and never
// quietly ignored: a screen showing something the server did not keep is
// worse than an error.
func TestMiniappSettings_RefusesValuesItDoesNotUnderstand(t *testing.T) {
	store := newStubSettings()
	handler := patchSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, nil)
	initData := signInitData(t, `{"id":42,"first_name":"Аня"}`, time.Now())

	for name, body := range map[string]any{
		"a language that does not exist": map[string]any{"locale": "KL"},
		"a timezone that does not load":  map[string]any{"timezone": "Middle/Earth"},
		"an unknown notification":        map[string]any{"notify": map[string]any{"kind": "everything", "on": true}},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/me/settings", initData, body))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", recorder.Code)
			}
		})
	}

	// An empty timezone isn't a bad value: it is how somebody goes back
	// to following the chat's zone.
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/me/settings",
		initData, map[string]any{"timezone": ""}))
	if recorder.Code != http.StatusOK {
		t.Fatalf("clearing the timezone = %d, want 200: %s", recorder.Code, recorder.Body)
	}
}

func TestPersonalSettingsPatchRollsBackOnFailure(t *testing.T) {
	store := newStubSettings()
	deps := grantedDeps()
	deps.RunTx = func(ctx context.Context, write func(context.Context) error) error {
		before := *store
		err := write(ctx)
		if err != nil {
			*store = before
		}
		return err
	}
	handler := patchSettingsHandler(deps, store, nil, nil)
	initData := signInitData(t, `{"id":42,"first_name":"Tester"}`, time.Now())
	for _, tc := range []struct {
		name    string
		zone    string
		readErr error
		status  int
	}{
		{name: "invalid timezone", zone: "Invalid/Zone", status: http.StatusBadRequest},
		{name: "readback failure", zone: "UTC", readErr: errors.New("read failed"), status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store.zoneErr = tc.readErr
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/me/settings",
				initData, map[string]any{"locale": "EN", "timezone": tc.zone}))
			if rec.Code != tc.status || store.locale != nil || store.zone != nil {
				t.Fatalf("status=%d, locale=%v, zone=%v, response=%s", rec.Code, store.locale, store.zone, rec.Body)
			}
		})
	}
}

type transactionalSettingsStub struct {
	*stubSettings
}

func (s transactionalSettingsStub) UpdateChatSettings(ctx context.Context, id common.ChatID, write func(context.Context) error) error {
	before := s.settings[id.Value]
	err := write(ctx)
	if err != nil {
		s.settings[id.Value] = before
	}
	return err
}

func TestChatSettingsPatchRollsBackOnReadbackFailure(t *testing.T) {
	store := transactionalSettingsStub{newStubSettings()}
	chatID := common.ChatID{Value: -100}
	store.settings[chatID.Value] = chat.Settings{ChatID: chatID, Active: true}
	failure := errors.New("notification settings read failed")
	enabled := true
	_, err := updateManagedChatSettings(t.Context(), store, &fakeSwitchboard{readErr: failure}, chatID, chatPatch{PreferHLTVFlag: &enabled})
	if !errors.Is(err, failure) || store.settings[chatID.Value].PreferHLTVFlags {
		t.Fatalf("stored settings = %+v (error: %v)", store.settings[chatID.Value], err)
	}
}

type fakeSwitchboard struct {
	set     map[string]bool
	readErr error
}

func (f *fakeSwitchboard) NotifyEnabled(context.Context, common.NotifyScope, int64, string) (bool, error) {
	return false, nil
}

func (f *fakeSwitchboard) NotifySettings(context.Context, common.NotifyScope, int64) (map[string]bool, error) {
	return f.set, f.readErr
}

func (f *fakeSwitchboard) SetNotifyEnabled(_ context.Context, _ common.NotifyScope, _ int64, kind string, on bool) error {
	if f.set == nil {
		f.set = map[string]bool{}
	}
	f.set[kind] = on
	return nil
}

func (f *fakeSwitchboard) NotifySubjects(_ context.Context, _ common.NotifyScope, _ string, c []int64) ([]int64, error) {
	return c, nil
}

type auxiliaryChatSettingsStub struct {
	oddsSettingsStub
	oddsErr, mediaErr, previewErr error
}

func (s *auxiliaryChatSettingsStub) OddsPolicy(context.Context, common.ChatID) (prediction.OddsPolicy, error) {
	return prediction.DefaultOddsPolicy(), s.oddsErr
}

func (s *auxiliaryChatSettingsStub) PollMediaMode(context.Context, common.ChatID) (string, error) {
	return "NONE", s.mediaErr
}

func (s *auxiliaryChatSettingsStub) PollPreviewMatch(context.Context, common.ChatID) (*common.MatchID, error) {
	return nil, s.previewErr
}

func TestChatSettingsPollImageDefaultsAndOverrides(t *testing.T) {
	for _, tt := range []struct {
		name  string
		store common.NotifySwitchboard
		want  string
	}{
		{"missing", nil, "PHOTO"},
		{"no preference", &fakeSwitchboard{}, "PHOTO"},
		{"result animation only", &fakeSwitchboard{set: map[string]bool{"widget_motion": true}}, "PHOTO"},
		{"legacy disabled", &fakeSwitchboard{set: map[string]bool{"poll_media": false}}, "NONE"},
		{"legacy animated", &fakeSwitchboard{set: map[string]bool{"poll_media": true, "widget_motion": true}}, "ANIMATION"},
		{"explicit override", &auxiliaryChatSettingsStub{oddsSettingsStub: oddsSettingsStub{fakeSwitchboard: &fakeSwitchboard{set: map[string]bool{"poll_media": true}}}}, "NONE"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v, err := chatSettingsView(t.Context(), tt.store, chat.Settings{ChatID: common.ChatID{Value: -10}})
			if err != nil || v.PollMediaMode != tt.want {
				t.Fatalf("mode %q, err %v", v.PollMediaMode, err)
			}
			for _, entry := range v.Notify {
				if entry.Kind == "poll_media" {
					if entry.On != (tt.want != "NONE") {
						t.Fatal("switch and mode disagree")
					}
					return
				}
			}
			t.Fatal("missing poll media switch")
		})
	}
}

func TestChatSettingsViewPropagatesAuxiliaryReadErrors(t *testing.T) {
	failure := errors.New("auxiliary settings read failed")
	for _, tc := range []struct {
		name  string
		store auxiliaryChatSettingsStub
	}{
		{name: "odds", store: auxiliaryChatSettingsStub{oddsErr: failure}},
		{name: "media", store: auxiliaryChatSettingsStub{mediaErr: failure}},
		{name: "preview", store: auxiliaryChatSettingsStub{previewErr: failure}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.store.fakeSwitchboard = &fakeSwitchboard{}
			if _, err := chatSettingsView(t.Context(), &tc.store, chat.Settings{}); !errors.Is(err, failure) {
				t.Fatalf("read error = %v, want %v", err, failure)
			}
		})
	}
}

func TestChatLeaderboardSizePatchAcceptsOnlyOfferedChoices(t *testing.T) {
	for _, size := range []int{5, 10, 15, -1, 0, 20, -2} {
		store := newStubSettings()
		settings := chat.Settings{ChatID: common.ChatID{Value: -100}, ResultLeaderboardSize: 5}
		err := applyChatPatch(context.Background(), store, nil, settings, chatPatch{ResultLeaderboardSize: &size})
		valid := size == 5 || size == 10 || size == 15 || size == -1
		if valid {
			if err != nil || store.settings[-100].ResultLeaderboardSize != size {
				t.Fatalf("size %d: %v", size, err)
			}
		} else if err == nil {
			t.Fatalf("accepted unsupported size %d", size)
		}
	}
}

type oddsSettingsStub struct {
	*stubSettings
	*fakeSwitchboard
	policy prediction.OddsPolicy
	writes int
}

func (s *oddsSettingsStub) OddsPolicy(context.Context, common.ChatID) (prediction.OddsPolicy, error) {
	return s.policy, nil
}
func (s *oddsSettingsStub) SetOddsPolicy(_ context.Context, _ common.ChatID, p prediction.OddsPolicy) error {
	s.policy = p
	s.writes++
	return nil
}
func TestOddsPolicySettingsRequirePermissionAndRoundTrip(t *testing.T) {
	store := &oddsSettingsStub{stubSettings: newStubSettings(), fakeSwitchboard: &fakeSwitchboard{}, policy: prediction.DefaultOddsPolicy()}
	store.settings[-100] = chat.Settings{ChatID: common.ChatID{Value: -100}, Active: true, Locale: common.LocaleRU, Timezone: "UTC"}
	authz := &stubAuthz{}
	mux := http.NewServeMux()
	mux.Handle("PATCH /api/miniapp/v1/chats/{id}/settings", patchChatSettingsHandler(grantedDeps(), store, store, authz))
	policy := prediction.OddsPolicy{Enabled: true, Mode: prediction.OddsSeparate, Rankings: "SINGLE", Primary: "ODDS"}
	request := func(p prediction.OddsPolicy) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/chats/-100/settings", signInitData(t, `{"id":42,"first_name":"Аня"}`, time.Now()), map[string]any{"odds_policy": p}))
		return rec
	}
	if rec := request(policy); rec.Code != http.StatusForbidden || store.writes != 0 {
		t.Fatalf("unauthorized write: %d %d", rec.Code, store.writes)
	}
	authz.allow = true
	invalid := policy
	invalid.Mode = "UNKNOWN"
	if rec := request(invalid); rec.Code != http.StatusBadRequest || store.writes != 0 {
		t.Fatalf("invalid write: %d %d", rec.Code, store.writes)
	}
	rec := request(policy)
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	var dto chatSettingsDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.OddsPolicy != policy || store.policy != policy || store.writes != 1 {
		t.Fatalf("round trip: %+v %+v", dto.OddsPolicy, store.policy)
	}
}

func TestMiniAppAdminChatSettingsRecheckPermissionOnRead(t *testing.T) {
	store := newStubSettings()
	id := common.ChatID{Value: -42}
	store.settings[id.Value] = chat.Settings{ChatID: id, Title: "Managed group", Active: true, Locale: common.LocaleEN, Timezone: "UTC"}
	authz := &stubAuthz{allow: true}
	handler := getChatSettingsHandler(grantedDeps(), store, nil, authz)
	token := signInitData(t, `{"id":42}`, time.Now())
	for _, tc := range []struct {
		allow bool
		want  int
	}{
		{true, http.StatusOK},
		{false, http.StatusForbidden},
	} {
		authz.allow = tc.allow
		req := settingsRequest(t, http.MethodGet, "/api/miniapp/v1/chats/-42/settings", token, nil)
		req.SetPathValue("id", "-42")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.want || authz.asked != id || authz.askedP != chat.PermissionManageGroupSettings {
			t.Fatalf("status=%d chat=%v permission=%v body=%s", w.Code, authz.asked, authz.askedP, w.Body)
		}
		if bytes.Contains(w.Body.Bytes(), []byte("Managed group")) != tc.allow {
			t.Fatalf("unexpected visibility: %s", w.Body)
		}
	}
}

type recordingAdminActions struct{ actions []chat.AdminAction }

func (r *recordingAdminActions) Record(_ context.Context, action chat.AdminAction) error {
	r.actions = append(r.actions, action)
	return nil
}

func (r *recordingAdminActions) Recent(context.Context, common.ChatID, int) ([]chat.AdminAction, error) {
	return r.actions, nil
}

func TestMiniAppAdminSettingsAuditNamesTheVerifiedActor(t *testing.T) {
	store := newStubSettings()
	id := common.ChatID{Value: -42}
	store.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, Timezone: "UTC"}
	audit := &recordingAdminActions{}
	deps := grantedDeps()
	deps.AdminActions = audit
	authz := &stubAuthz{}
	handler := patchChatSettingsHandler(deps, store, nil, authz)
	token := signInitData(t, `{"id":42,"first_name":"Sam","last_name":"Lee"}`, time.Now())
	for _, allow := range []bool{false, true} {
		authz.allow = allow
		req := settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/chats/-42/settings", token, map[string]string{"locale": "RU"})
		req.SetPathValue("id", "-42")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if !allow && (w.Code != http.StatusForbidden || len(audit.actions) != 0) {
			t.Fatalf("denied write was recorded: status=%d actions=%v", w.Code, audit.actions)
		}
		if allow && (w.Code != http.StatusOK || len(audit.actions) != 1) {
			t.Fatalf("successful write audit: status=%d actions=%v body=%s", w.Code, audit.actions, w.Body)
		}
	}
	action := audit.actions[0]
	if action.ChatID != id || action.ActorID.Value != 42 || action.ActorName != "Sam Lee" || action.Kind != "miniapp_settings" {
		t.Fatalf("unexpected action: %+v", action)
	}
}

func TestUnknownTournamentLayoutRejectedBeforeWrite(t *testing.T) {
	store := newStubSettings()
	invalid := chat.EventTableMode(42)
	if err := applyChatPatch(t.Context(), store, nil, chat.Settings{}, chatPatch{EventTableMode: &invalid}); err != errInvalidSetting {
		t.Fatal("accepted invalid report choice")
	}
}

func TestUnknownNotificationModeRejectedBeforeWrite(t *testing.T) {
	store := newStubSettings()
	invalid := chat.NotificationMode(-1)
	if err := applyChatPatch(t.Context(), store, nil, chat.Settings{}, chatPatch{NotificationMode: &invalid}); err != errInvalidSetting {
		t.Fatal("accepted invalid notification mode")
	}
}

func TestQuietHoursValidationPreservesStoredWindow(t *testing.T) {
	start, end, earlier := 0, 420, 390
	clear, negative, overflow := -1, -2, 1440
	s := chat.Settings{QuietSilent: true}
	if err := applyQuietHours(&s, chatPatch{QuietFrom: &start}); !errors.Is(err, errInvalidSetting) {
		t.Error("incomplete new window accepted")
	}
	if err := applyQuietHours(&s, chatPatch{QuietFrom: &start, QuietTo: &end}); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []chatPatch{{QuietTo: &start}, {QuietFrom: &negative}, {QuietTo: &overflow}, {QuietFrom: &overflow, QuietTo: &clear}} {
		if err := applyQuietHours(&s, patch); !errors.Is(err, errInvalidSetting) {
			t.Error("invalid quiet hours accepted")
		}
		if !s.QuietHoursSet() || *s.QuietFromMinute != 0 || *s.QuietToMinute != 420 {
			t.Fatal("invalid input changed existing quiet hours")
		}
	}
	if err := applyQuietHours(&s, chatPatch{QuietTo: &earlier}); err != nil || *s.QuietFromMinute != 0 || *s.QuietToMinute != earlier {
		t.Fatal("partial update lost midnight")
	}
	if err := applyQuietHours(&s, chatPatch{QuietFrom: &clear}); err != nil || s.QuietHoursSet() || !s.QuietSilent {
		t.Fatal("explicit clear changed the delivery preference")
	}
}

func TestChatSettingsPatchCannotSkipGameDisableApproval(t *testing.T) {
	store := newStubSettings()
	id := common.ChatID{Value: -100}
	store.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, EnabledGames: []competition.GameCode{competition.GameCS2}}
	mux := http.NewServeMux()
	mux.Handle("PATCH /api/miniapp/v1/chats/{id}/settings", patchChatSettingsHandler(grantedDeps(), store, &fakeSwitchboard{}, &stubAuthz{allow: true}))
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, settingsRequest(t, http.MethodPatch, "/api/miniapp/v1/chats/-100/settings",
		signInitData(t, `{"id":42}`, time.Now()), map[string]any{"game": map[string]any{"game": "cs2", "enabled": false, "auto_subscribe": true}, "quiet_silent": true}))
	if res.Code != http.StatusConflict || len(store.games) > 0 || len(store.auto) > 0 || store.settings[id.Value].QuietSilent {
		t.Fatalf("expected approval required with no partial changes, got %d", res.Code)
	}
}

func TestOddsPresets(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     prediction.OddsMode
		enabled  bool
		rankings string
	}{
		{"points", prediction.OddsInfo, false, "SINGLE"},
		{"info", prediction.OddsInfo, true, "SINGLE"},
		{"dual", prediction.OddsInstant, true, "BOTH"},
		{"contest", prediction.OddsSeparate, true, "BOTH"},
	} {
		store := &oddsSettingsStub{stubSettings: newStubSettings(), fakeSwitchboard: &fakeSwitchboard{}, policy: prediction.DefaultOddsPolicy()}
		id := common.ChatID{Value: -100}
		store.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, Timezone: "UTC", PointsMode: competition.PointsExact}
		view, err := updateManagedChatSettings(t.Context(), store, store, id, chatPatch{OddsPreset: &tc.name})
		want := competition.PointsExact
		if tc.name == "dual" {
			want = competition.PointsSeries
		}
		if err != nil || view.PointsMode != want || view.OddsPolicy.Mode != tc.mode || view.OddsPolicy.Enabled != tc.enabled || view.OddsPolicy.Rankings != tc.rankings || view.OddsPolicy.Primary != "STANDARD" {
			t.Fatalf("%s %v %+v %v", tc.name, err, view.OddsPolicy, view.PointsMode)
		}
		_, err = updateManagedChatSettings(t.Context(), store, store, id, chatPatch{OddsPreset: &tc.name, PointsMode: &want})
		if err == nil || store.writes != 1 {
			t.Fatal("mixed settings accepted")
		}
	}
}
