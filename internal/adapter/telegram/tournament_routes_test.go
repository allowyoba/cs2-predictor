package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"slices"
	"strings"
	"testing"
)

func TestTournamentReaderNeverBecomesManager(t *testing.T) {
	h, s, ids, calls := setupCleanupTest(t)
	h.Scoring = &dataScoring{leaderboard: []scoring.UserStanding{{UserID: common.UserID{Value: 1}, DisplayName: "Player", Points: 1, Predictions: 1}}}
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		return buttons
	}
	id := ids[0]
	detail := tournamentDetailsRoute(id, false, 0)
	list := tap("tour:read")
	if !slices.Contains(list, detail) || !slices.Contains(list, dashboardRoute("home", s.ChatID)) || containsPrefix(list, "tour:cleanup") {
		t.Fatal("reader entered administration")
	}
	buttons := tap(detail)
	board := eventBoardRoute(id, 0, detail)
	if !slices.Contains(buttons, board) || !slices.Contains(buttons, "tour:read") || containsPrefix(buttons, "unsubscribe:") {
		t.Fatal("reader detail gained management")
	}
	if !slices.Contains(tap(board), detail) {
		t.Fatal("rank lost event")
	}
	if !slices.Contains(tap(cbEventView(id)), cbUnsubscribe(id)) {
		t.Fatal("manager cannot edit")
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleMember})
	if containsPrefix(tap(cbEventView(id)), "unsubscribe:") {
		t.Fatal("revoked manager can edit")
	}
}

func TestTournamentRankRoundTrip(t *testing.T) {
	id := common.NewEventID()
	for _, manager := range []bool{false, true} {
		for _, page := range []int{0, 2, 10000} {
			back := tournamentDetailsRoute(id, manager, page)
			data := sampleCallback(leaderboardPageData(scoring.ForEvent(id), 999, back, scoring.OrderAccuracy), true)
			if len(chatScope(common.ChatID{Value: -1 << 63}).prefix()+data) > callbackDataLimit {
				t.Fatal("oversized rank action")
			}
			plain, order := splitOrder(data)
			if order != scoring.OrderAccuracy || !hasSample(data) {
				t.Fatal("lost order")
			}
			parsed, n, prev, err := parseEventBoard(strings.Split(plain, ":"))
			if err != nil || parsed != id || n != 999 || prev != back {
				t.Fatalf("invalid round trip %s %v", prev, err)
			}
		}
	}
}

func TestTournamentTopicRequiresPermission(t *testing.T) {
	h, s, ids, calls := setupCleanupTest(t)
	data := tournamentDetailsRoute(ids[0], false, 0)
	cb := dmCallback(data)
	cb.Message.Chat = Chat{ID: s.ChatID.Value, Type: "supergroup"}
	cb.Message.MessageThreadID = int64Ptr(44)
	for _, role := range []chat.MemberRole{chat.RoleAdministrator, chat.RoleMember} {
		*calls = nil
		h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: role})
		if _, err := h.routeCallback(t.Context(), cb, s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		if slices.Contains(buttons, cbEventTopic(ids[0])) != (role == chat.RoleAdministrator) || containsPrefix(buttons, "unsubscribe:") {
			t.Fatal("wrong topic actions")
		}
	}
}

type tournamentOddsStore struct{ *oddsModesStore }

func (*tournamentOddsStore) OddsLeaderboardPeriod(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return []scoring.UserStanding{{Rank: 1, DisplayName: "Player", Points: 100, Predictions: 1}}, nil
}

func TestTournamentOddsReturnToOriginalCard(t *testing.T) {
	h, s, ids, calls := setupCleanupTest(t)
	policy := prediction.DefaultOddsPolicy()
	policy.Enabled = true
	policy.Rankings = "BOTH"
	store := &tournamentOddsStore{&oddsModesStore{policy: policy}}
	h.Odds = store
	h.Scoring = &dataScoring{leaderboard: []scoring.UserStanding{{Rank: 1, UserID: common.UserID{Value: 1}, DisplayName: "Player", Points: 1, Predictions: 1}}}
	back := tournamentDetailsRoute(ids[0], false, 7)
	standard := eventBoardRoute(ids[0], 0, back)
	odds := oddsBoardRoute(scoring.ForEvent(ids[0]), 0, back)
	for _, data := range []string{standard, odds} {
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		if len(buttons) == 0 || buttons[len(buttons)-1] != back || !slices.Contains(buttons, ternary(data == standard, odds, standard)) {
			t.Fatalf("missing switch or return %v", buttons)
		}
	}
	store.policy.Rankings = "SINGLE"
	store.policy.Primary = "ODDS"
	*calls = nil
	if _, err := h.routeCallback(t.Context(), dmCallback(standard), s, standard); err != nil {
		t.Fatal(err)
	}
	buttons, _ := findKeyboardButtons(*calls)
	if !slices.Contains(buttons, back) || slices.Contains(buttons, standard) {
		t.Fatal("wrong odds-only return")
	}
}

func TestRankingSwitchRetainsPeriodAndGame(t *testing.T) {
	h, s, _, calls := setupCleanupTest(t)
	policy := prediction.DefaultOddsPolicy()
	policy.Enabled = true
	policy.Rankings = "BOTH"
	h.Odds = &tournamentOddsStore{&oddsModesStore{policy: policy}}
	h.Scoring = &dataScoring{}
	for _, tc := range []struct {
		period scoring.StatsPeriod
		back   string
	}{
		{scoring.ForYear(2026).ForGame(competition.GameCS2), "rank:years"},
		{scoring.ForMonth(2026, 1).ForGame(competition.GameDota2), "rank:months:2026"},
		{scoring.AllTime(), "g:stats"},
	} {
		points := leaderboardPageData(tc.period, 0, tc.back)
		odds := oddsBoardRoute(tc.period, 0, tc.back)
		for _, data := range []string{points, odds, points} {
			*calls = nil
			if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
				t.Fatal(err)
			}
			buttons, _ := findKeyboardButtons(*calls)
			if len(buttons) == 0 || buttons[len(buttons)-1] != tc.back || !slices.Contains(buttons, points) || !slices.Contains(buttons, odds) {
				t.Fatalf("lost period on %s: %v", data, buttons)
			}
			if !strings.HasPrefix(allButtonLabels(*calls)[data], "✓ ") {
				t.Fatal("missing selected tab")
			}
		}
	}
}

type rankingHistory struct {
	*dataScoring
	ids []common.EventID
}

func (r rankingHistory) AvailableEventIDs(context.Context, common.ChatID) ([]common.EventID, error) {
	return r.ids, nil
}

func TestRankingHistoryPastTwentyEvents(t *testing.T) {
	h, s, _, calls := setupCleanupTest(t)
	history := rankingHistory{dataScoring: &dataScoring{}}
	catalog := &dataCatalog{events: map[common.EventID]competition.Event{}}
	for range 21 {
		id := common.NewEventID()
		catalog.events[id] = competition.Event{ID: id, Game: competition.GameCS2, Name: "Final", Status: competition.EventFinished}
		history.ids = append(history.ids, id)
	}
	h.Catalog = catalog
	h.Scoring = history
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		return buttons
	}
	if !slices.Contains(tap("rank:events:0"), "rank:events:1") || !slices.Contains(tap("rank:events:1"), "rank:events:2") {
		t.Fatal("unreachable event page")
	}
	back := "rank:events:2"
	route := eventBoardRoute(history.ids[20], 0, back)
	if !slices.Contains(tap(back), route) || !slices.Contains(tap(route), back) {
		t.Fatal("missing last tournament or lost list page")
	}
}

func TestRetiredRankingMenusExpire(t *testing.T) {
	h, s, _, _ := setupCleanupTest(t)
	for _, data := range []string{"stats:year:2026:menu", "stats:month:2026-01:months:2026", "stats:all", "stats:events", "stats:ob:a:-::0", "stats:p:a:0"} {
		answered, err := h.routeCallback(t.Context(), dmCallback(data), s, data)
		if err != nil || !answered {
			t.Fatalf("old menu was not acknowledged: %s", data)
		}
	}
}
