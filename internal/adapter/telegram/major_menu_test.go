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
)

type majorMenuChats struct {
	*fakeChats
	scoring.MajorFinalStore
	on     bool
	layout scoring.MajorFinalLayout
	writes int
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
	store := &majorMenuChats{fakeChats: h.Chats.(*fakeChats)}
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
		if !slices.Contains(buttons, a.route("a")) || !slices.Contains(buttons, tournamentDetailsRoute(id, true, 7)) || store.writes != i {
			t.Fatal("preview")
		}
		for range 2 {
			if !slices.Contains(tap(a.route("a")), "tour:list:7") {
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
