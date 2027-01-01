package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"slices"
	"testing"
	"time"
)

type majorMenuChats struct {
	*fakeChats
	scoring.MajorFinalStore
	on     bool
	layout scoring.MajorFinalLayout
	writes int
	window scoring.FinalStageWindow
}

func (m *majorMenuChats) FinalStageWindow(context.Context, common.EventID) (scoring.FinalStageWindow, error) {
	return m.window, nil
}
func (m *majorMenuChats) MajorFinalEnabled(context.Context, common.ChatID, common.EventID) (bool, error) {
	return m.on, nil
}
func (m *majorMenuChats) SetMajorFinalEnabled(_ context.Context, _ common.ChatID, _ common.EventID, on bool) error {
	m.on = on
	m.writes++
	return nil
}
func (m *majorMenuChats) MajorFinalLayout(context.Context, common.ChatID, common.EventID) (scoring.MajorFinalLayout, error) {
	return m.layout, nil
}
func (m *majorMenuChats) SetMajorFinalLayout(_ context.Context, _ common.ChatID, _ common.EventID, l scoring.MajorFinalLayout) (bool, error) {
	m.layout = l
	m.writes++
	return true, nil
}

func TestMajorMenuPreviewAndRepeatedApply(t *testing.T) {
	h, s, ids, calls := setupCleanupTest(t)
	id := ids[0]
	cat := h.Catalog.(*dataCatalog)
	event := cat.events[id]
	event.Game = competition.GameCS2
	cat.events[id] = event
	store := &majorMenuChats{fakeChats: h.Chats.(*fakeChats), window: scoring.FinalStageWindow{Deadline: h.Clock.Now().Add(time.Hour), Matches: 3, StageThree: true}}
	h.Chats = store
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		return buttons
	}
	for i, choice := range []string{"on", "1", "2", "0", "off"} {
		a := majorAction{id, 7, choice}
		buttons := tap(a.route("p"))
		confirm := a.route("a")
		if choice == "on" {
			confirm += "." + windowStamp(store.window)
		}
		if !slices.Contains(buttons, confirm) || !slices.Contains(buttons, tournamentDetailsRoute(id, true, 7)) || store.writes != i {
			t.Fatal("preview")
		}
		for range 2 {
			if !slices.Contains(tap(confirm), "tour:list:7") {
				t.Fatal("lost list page")
			}
		}
		if store.writes != i+1 {
			t.Fatal("repeated write")
		}
	}
	a := majorAction{id, 7, "on"}
	tap(a.route("p"))
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleMember})
	data := a.route("a")
	if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); !errors.Is(err, chat.ErrAccessDenied) || store.on {
		t.Fatal("role revocation ignored")
	}
}

func TestMajorBoardOrigins(t *testing.T) {
	id := common.NewEventID()
	for _, back := range []string{tournamentDetailsRoute(id, false, 500), tournamentDetailsRoute(id, true, 500), "rank:events:0", "rank:events:500"} {
		board := sampleCallback(leaderboardPageData(scoring.ForEvent(id), 99, back, scoring.OrderAccuracy), true)
		for _, origin := range []string{back, board} {
			if origin == back && back[:4] == "rank" {
				continue
			}
			data := majorBoardRoute(origin, 99)
			event, page, got, err := parseMajorBoard(data)
			if err != nil || event != id || page != 99 || got != origin || len(chatScope(common.ChatID{Value: -1 << 63}).prefix()+data) > 64 {
				t.Fatalf("invalid board %s %v", origin, err)
			}
		}
	}
}

func TestDotaFinalStageConfirmation(t *testing.T) {
	h, s, ids, calls := setupCleanupTest(t)
	id := ids[0]
	cat := h.Catalog.(*dataCatalog)
	event := cat.events[id]
	event.Game = competition.GameDota2
	event.Name = "Cup"
	cat.events[id] = event
	store := &majorMenuChats{fakeChats: h.Chats.(*fakeChats), window: scoring.FinalStageWindow{Deadline: h.Clock.Now().Add(time.Hour), Matches: 7}}
	h.Chats = store
	action := majorAction{id, 7, "on"}
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		return buttons
	}
	confirm := func() string { return action.route("a") + "." + windowStamp(store.window) }
	initial := confirm()
	if !slices.Contains(tap(action.route("p")), initial) {
		t.Fatal("missing confirmation")
	}
	store.window.Matches++
	if !slices.Contains(tap(initial), confirm()) || store.writes != 0 {
		t.Fatal("changed schedule accepted")
	}
	old := confirm()
	store.window.Deadline = h.Clock.Now()
	tap(old)
	if store.writes != 0 {
		t.Fatal("accepted after deadline")
	}
	store.window.Deadline = h.Clock.Now().Add(time.Hour)
	for _, name := range []string{"Cup Qualifier", "Квалификация", "Regional RMR"} {
		event.Name = name
		cat.events[id] = event
		tap(confirm())
		if store.writes != 0 {
			t.Fatal("qualifier accepted")
		}
	}
	event.Name = "Cup"
	cat.events[id] = event
	tap(confirm())
	if !store.on || store.writes != 1 {
		t.Fatal("valid confirmation rejected")
	}
	action.page = (1 << 20) - 1
	if len(chatScope(common.ChatID{Value: -1 << 63}).prefix()+confirm()) > 64 {
		t.Fatal("callback too long")
	}
}
