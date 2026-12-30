package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

type favoriteTestStore struct {
	*fakeChats
	choice       subscription.Favorite
	mode         subscription.ReminderMode
	actor        common.UserID
	saves, modes int
}

func (s *favoriteTestStore) TeamList(context.Context, common.UserID, common.ChatID, int) ([]subscription.Favorite, bool, error) {
	return []subscription.Favorite{s.choice}, false, nil
}
func (s *favoriteTestStore) TeamChoice(_ context.Context, _ common.UserID, _ common.ChatID, id common.TeamID) (*subscription.Favorite, error) {
	if id != s.choice.Team {
		return nil, nil
	}
	item := s.choice
	return &item, nil
}
func (s *favoriteTestStore) SaveFavorite(_ context.Context, user common.UserID, _ common.TeamID, on bool) error {
	s.actor = user
	s.saves++
	s.choice.Saved = on
	return nil
}
func (s *favoriteTestStore) ReminderMode(context.Context, common.UserID) (subscription.ReminderMode, error) {
	return s.mode, nil
}
func (s *favoriteTestStore) SetReminderMode(_ context.Context, user common.UserID, m subscription.ReminderMode) error {
	s.actor = user
	s.modes++
	s.mode = m
	return nil
}

type teamFormFake struct {
	playerDayFake
	reads int
}

func (s *teamFormFake) TeamForm(_ context.Context, _ common.ChatID, user common.UserID, _ common.TeamID, _ time.Time) (scoring.TeamForm, error) {
	s.reads++
	me := scoring.UserStanding{Rank: 2, Points: 5, Predictions: 4, CorrectPredictions: 3, UserID: user, DisplayName: "A & B"}
	return scoring.TeamForm{Mine: me, Leaders: []scoring.UserStanding{me}}, nil
}

func TestFavoriteControlsArePrivateAndSeparateFromFollows(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, fake := newTestHandler(t, server)
	h.Clock = common.FixedClock(time.Now())
	id, user, team := common.ChatID{Value: -1001234567890}, common.UserID{Value: 42}, common.NewTeamID()
	fake.settings[id.Value] = chat.Settings{ChatID: id, Title: "Group", Active: true, Locale: common.LocaleEN}
	store := &favoriteTestStore{fakeChats: fake, choice: subscription.Favorite{Team: team, Name: "Alpha", Game: "CS2"}, mode: subscription.RemindersOff}
	h.Chats = store
	roles := membershipByGroup{id: chat.RoleMember}
	h.Authorization = chat.NewAuthorizationService(store, roles)
	stats := &teamFormFake{}
	stats.groups = []common.ChatID{id}
	h.Scoring = stats
	targets := &fakeTargets{}
	h.Targets = targets
	h.Catalog = &dataCatalog{teams: []competition.Team{{ID: team, Name: "Alpha"}}}
	open := func(action, arg, query string) map[string]any {
		t.Helper()
		route := (favoritesView{origin: "m", group: fake.settings[id.Value]}).route(action, arg)
		if action == "list" {
			route = favoriteListRoute("m", id, 0)
		}
		view, err := h.Menu(t.Context(), user, common.LocaleEN, common.MenuAction{Callback: route, Search: query})
		if err != nil || len(view.Messages) != 1 {
			t.Fatalf("missing view: %v", err)
		}
		var row map[string]any
		if err := json.Unmarshal(view.Messages[0], &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	key := compactUUID(team.Value)
	lookup := open("list", "0", "Alpha")
	if !strings.Contains(allButtonLabels([]map[string]any{lookup})[(favoritesView{origin: "m", group: fake.settings[id.Value]}).route("open", key)], "Alpha") {
		t.Fatal("search")
	}
	added := open("save", key, "")
	open("save", key, "")
	if store.saves != 1 {
		t.Fatal("duplicate favorite write")
	}
	if store.actor != user || !store.choice.Saved || store.mode != subscription.RemindersOff || len(targets.subs) > 0 {
		t.Fatal("unexpected preference change")
	}
	text, _ := added["text"].(string)
	if !strings.Contains(text, "75%") || !strings.Contains(text, "A &amp; B") {
		t.Fatal("team form")
	}
	if _, ok := allButtonLabels([]map[string]any{added})[cbTargetSubscribe(team)]; ok {
		t.Fatal("member sees group controls")
	}
	open("mode", "favorites", "")
	open("mode", "favorites", "")
	if store.modes != 1 {
		t.Fatal("duplicate reminder write")
	}
	if store.mode != subscription.RemindersFavorites || store.actor != user {
		t.Fatal("opt in")
	}
	roles[id] = chat.RoleAdministrator
	manager := open("open", key, "")
	labels := allButtonLabels([]map[string]any{manager})
	if !strings.Contains(labels[cbTargetSubscribe(team)], "Group") {
		t.Fatal("group missing from admin action")
	}
	scoped := chatScope(id).prefix() + cbTargetSubscribe(team)
	if len(scoped) > callbackDataLimit {
		t.Fatal("scoped action too long")
	}
	roles[id] = chat.RoleMember
	_, _ = h.Menu(t.Context(), user, common.LocaleEN, common.MenuAction{Callback: scoped})
	if len(targets.subs) != 0 {
		t.Fatal("stale manager button")
	}
	reads := stats.reads
	roles[id] = chat.RoleLeft
	open("drop", key, "")
	open("mode", "all", "")
	if !store.choice.Saved || stats.reads != reads || store.mode != subscription.RemindersFavorites {
		t.Fatal("stale group or preference change")
	}
	if err := h.favoritesScreen(t.Context(), sendTarget(id, nil), user, common.LocaleEN, "fav:start", ""); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("group disclosure")
	}
	if len(*calls) > 0 {
		t.Fatal("menu sent telegram messages")
	}
}

func TestFavoritesRetainGroupAndBothPages(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, fake := newTestHandler(t, server)
	id := common.ChatID{Value: -1000000000883}
	team := common.NewTeamID()
	fake.settings[id.Value] = chat.Settings{ChatID: id, Title: "Scoped", Active: true}
	store := &favoriteTestStore{fakeChats: fake, choice: subscription.Favorite{Team: team, Name: "Alpha", Game: "CS2"}, mode: subscription.RemindersAll}
	h.Chats = store
	h.Authorization = chat.NewAuthorizationService(store, membershipByGroup{id: chat.RoleMember})
	for _, tc := range []struct{ origin, back string }{
		{"p", dashboardRoute("profile", id)}, {"n", callbackScope{origin: id.Value}.prefix() + "prefs:home"}, {"d7", playerCallback(id, 7)}, {"m", dashboardRoute("home", id)},
	} {
		v := favoritesView{origin: tc.origin, page: 4, group: fake.settings[id.Value]}
		tap := func(data string, want ...string) {
			t.Helper()
			*calls = nil
			if err := h.handleCallback(t.Context(), notifyCallback(data)); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(lastKeyboardCall(t, *calls)["reply_markup"])
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range want {
				if !strings.Contains(string(raw), "\""+key+"\"") {
					t.Fatalf("missing %s after %s", key, data)
				}
			}
		}
		detail := v.route("open", compactUUID(team.Value))
		tap(v.list(4), tc.back, detail, v.list(3))
		tap(detail, v.list(4))
		tap(v.route("mode", "all"), tc.back, detail)
	}
}

func TestFavoritesCallbackBudget(t *testing.T) {
	v := favoritesView{origin: "drs", page: 10000, group: chat.Settings{ChatID: common.ChatID{Value: -1 << 63}}}
	for _, action := range []string{"save", "drop", "open"} {
		data := v.route(action, compactUUID(common.NewTeamID().Value))
		var decoded favoritesView
		_, id, err := decoded.parseRoute(data)
		if len(data) > callbackDataLimit || err != nil || decoded.origin != v.origin || decoded.page != v.page || id != v.group.ChatID.Value {
			t.Fatalf("invalid %s callback length %d: %v", action, len(data), err)
		}
	}
}

func TestTeamFormShowsMyRankOnce(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	h := UpdateHandler{Texts: texts}
	me := scoring.UserStanding{Rank: 2, UserID: common.UserID{Value: 42}, DisplayName: "Player", Points: 5, Predictions: 4, CorrectPredictions: 3}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		form := scoring.TeamForm{Mine: me, Leaders: []scoring.UserStanding{me}}
		text := h.teamFormText(locale, form)
		if strings.Count(text, "75%") != 1 || strings.Contains(text, texts.Get("favorites.no_picks", locale)) {
			t.Fatal("listed player duplicated or marked absent")
		}
		form.Leaders = nil
		form.Mine.Rank = 7
		if !strings.Contains(h.teamFormText(locale, form), texts.Get("favorites.mine", locale, 7, 5, 75, 3, 4)) {
			t.Fatal("unlisted player missing")
		}
		form.Mine = scoring.UserStanding{}
		if !strings.Contains(h.teamFormText(locale, form), texts.Get("favorites.no_picks", locale)) {
			t.Fatal("missing empty state")
		}
	}
}
