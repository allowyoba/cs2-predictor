package telegram

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// A chat that has picked no game isn't a chat with nothing happening in
// it — it is a chat one tap away from everything working. These cover the
// screens where that tap has to be findable.

// The menu is the first screen anybody sees, so it is where the missing
// step belongs — and only while it is missing.
func TestMenu_PointsAFreshChatAtPickingItsGames(t *testing.T) {
	render := func(t *testing.T, games []competition.GameCode, dmContext bool) map[string]any {
		t.Helper()
		server, calls := newRecordingServer(t)
		defer server.Close()
		h, _ := newTestHandler(t, server)
		settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true, EnabledGames: games}
		if err := h.menu(context.Background(), sendTarget(settings.ChatID, nil), settings, dmContext); err != nil {
			t.Fatal(err)
		}
		return (*calls)[len(*calls)-1]
	}

	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	hint := texts.Get("menu.setup_games", common.LocaleRU)

	fresh := render(t, nil, true)
	text := recordedText(fresh)
	if !strings.Contains(text, hint) {
		t.Fatalf("expected the menu to name the missing step, got %q", text)
	}
	markup, _ := json.Marshal(fresh["reply_markup"])
	if !strings.Contains(string(markup), "cfg:games") {
		t.Fatalf("expected a direct route to the games screen, got %s", markup)
	}

	// Once a game is on, the hint has done its job and must get out of the
	// way — a permanent banner is just noise on every later visit.
	configured := render(t, []competition.GameCode{competition.GameCS2}, true)
	if text := recordedText(configured); strings.Contains(text, hint) {
		t.Fatalf("expected no setup hint once a game is enabled, got %q", text)
	}
}

// The subscription list is where somebody goes looking for tournaments, so
// an empty one has to say what to do — and in a group, who can do it.
func TestSubscribedEvents_EmptyStateOffersTheNextStep(t *testing.T) {
	render := func(t *testing.T, games []competition.GameCode, dmContext bool) map[string]any {
		t.Helper()
		server, calls := newRecordingServer(t)
		defer server.Close()
		h, _ := newTestHandler(t, server)
		settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true, EnabledGames: games}
		recipient := settings.ChatID
		if dmContext {
			recipient = common.ChatID{Value: 42}
			h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
		}
		if err := h.subscribedEvents(context.Background(), sendTarget(recipient, nil), settings, dmContext); err != nil {
			t.Fatal(err)
		}
		return (*calls)[len(*calls)-1]
	}
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}

	withGames := render(t, []competition.GameCode{competition.GameCS2}, true)
	text := recordedText(withGames)
	if !strings.Contains(text, texts.Get("events.empty", common.LocaleRU)) {
		t.Fatalf("expected the DM panel's empty state, got %q", text)
	}
	markup, _ := json.Marshal(withGames["reply_markup"])
	if !strings.Contains(string(markup), "tour:add") {
		t.Fatalf("expected the add-tournament button on an empty list, got %s", markup)
	}

	// No games picked: searching can't help yet, so the screen says the
	// real reason instead of "nothing found".
	noGames := render(t, nil, true)
	keys, _ := findKeyboardButtons([]map[string]any{noGames})
	if !slices.Contains(keys, "cfg:games") || slices.Contains(keys, "tour:add") {
		t.Fatal("empty game picker offered instead of game settings")
	}
	if text := recordedText(noGames); !strings.Contains(text, texts.Get("events.empty_no_games", common.LocaleRU)) {
		t.Fatalf("expected the no-games explanation, got %q", text)
	}

	// In the group itself the action isn't available to everyone, so the
	// text points at who can do it rather than offering a button that
	// would be refused.
	inGroup := render(t, []competition.GameCode{competition.GameCS2}, false)
	if text := recordedText(inGroup); !strings.Contains(text, texts.Get("events.empty_group", common.LocaleRU)) {
		t.Fatalf("expected the group wording, got %q", text)
	}
	groupMarkup, _ := json.Marshal(inGroup["reply_markup"])
	if strings.Contains(string(groupMarkup), "tour:add") {
		t.Fatalf("the add button belongs to the DM panel only, got %s", groupMarkup)
	}
}
