package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

type favoriteTestStore struct {
	*fakeChats
	choice subscription.Favorite
	mode   subscription.ReminderMode
	actor  common.UserID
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
	s.choice.Saved = on
	return nil
}
func (s *favoriteTestStore) ReminderMode(context.Context, common.UserID) (subscription.ReminderMode, error) {
	return s.mode, nil
}
func (s *favoriteTestStore) SetReminderMode(_ context.Context, user common.UserID, m subscription.ReminderMode) error {
	s.actor = user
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
		route := favoriteRoute(action, id, arg)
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
	lookup := open("home", "0", "Alpha")
	if !strings.Contains(allButtonLabels([]map[string]any{lookup})[favoriteRoute("info", id, key)], "Alpha") {
		t.Fatal("search")
	}
	added := open("add", key, "")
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
	open("remind", "favorites", "")
	if store.mode != subscription.RemindersFavorites || store.actor != user {
		t.Fatal("opt in")
	}
	roles[id] = chat.RoleAdministrator
	manager := open("info", key, "")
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
	open("remove", key, "")
	open("remind", "all", "")
	if !store.choice.Saved || stats.reads != reads || store.mode != subscription.RemindersFavorites {
		t.Fatal("stale group or preference change")
	}
	if err := h.favoritesScreen(t.Context(), sendTarget(id, nil), user, common.LocaleEN, "team:home", ""); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("group disclosure")
	}
	if len(*calls) > 0 {
		t.Fatal("menu sent telegram messages")
	}
}
