package telegram

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

// A chat following two games picks one before seeing its matches. These cover
// the picker, the narrowed list behind each button, and the picker's absence
// where it would have nothing to offer.

// upcomingGamesFixture subscribes the chat to one CS2 and one Dota 2
// tournament. The CS2 one has twelve matches, all sooner than the single Dota 2
// match, so a limit applied before the filter would hide Dota 2 entirely.
func upcomingGamesFixture(h *UpdateHandler, now time.Time) {
	cs, dota := common.NewEventID(), common.NewEventID()
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match := func(event common.EventID, name string, offset time.Duration) competition.Match {
		when := now.Add(offset)
		return competition.Match{ID: common.NewMatchID(), EventID: event, ScheduledAt: &when, Format: format,
			FirstTeam: &competition.Team{Name: name}}
	}
	var csMatches []competition.Match
	for i := range 12 {
		csMatches = append(csMatches, match(cs, fmt.Sprintf("CS Team %02d", i), time.Duration(i+1)*time.Hour))
	}
	h.Clock = common.FixedClock(now)
	h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: cs}, {EventID: dota}}}
	h.Catalog = &dataCatalog{
		events: map[common.EventID]competition.Event{
			cs:   {ID: cs, Name: "CS Major", Game: competition.GameCS2},
			dota: {ID: dota, Name: "The International", Game: competition.GameDota2},
		},
		unstartedMatches: map[common.EventID][]competition.Match{
			cs:   csMatches,
			dota: {match(dota, "Dota Team", 48*time.Hour)},
		},
	}
}

func tapUpcoming(t *testing.T, h *UpdateHandler, settings chat.Settings, data string) {
	t.Helper()
	cb := &CallbackQuery{ID: "cb", From: User{ID: 1}, Message: &Message{MessageID: 5, Chat: Chat{ID: settings.ChatID.Value, Type: "supergroup"}}, Data: &data}
	if _, err := h.routeCallback(context.Background(), cb, settings, data); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
}

func TestUpcoming_ChatWithSeveralGamesChoosesOneFirst(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	upcomingGamesFixture(h, time.Date(2026, 9, 8, 10, 0, 0, 0, time.UTC))
	// Stored order must not decide the button order.
	settings := statsSettings(competition.GameDota2, competition.GameCS2)

	tapUpcoming(t, h, settings, "menu:upcoming")

	body := lastText(*calls)
	if !strings.Contains(body, ru(t, "upcoming.choose_game")) {
		t.Fatalf("expected a game prompt, got %q", body)
	}
	if strings.Contains(body, "<code>") {
		t.Fatalf("the picker must not list matches yet: %q", body)
	}
	buttons, _ := findKeyboardButtons(*calls)
	if want := []string{"menu:upcoming:c", "menu:upcoming:d", "menu:main"}; !slices.Equal(buttons, want) {
		t.Fatalf("buttons = %v, want %v", buttons, want)
	}
}

func TestUpcoming_GameButtonListsOnlyThatGame(t *testing.T) {
	cases := []struct {
		name, data, labelKey string
		wanted, foreign      string
		wantMatches          int
	}{
		{name: "dota", data: "menu:upcoming:d", labelKey: "game.dota2_short", wanted: "Dota Team", foreign: "CS Team", wantMatches: 1},
		{name: "cs2", data: "menu:upcoming:c", labelKey: "game.cs2_short", wanted: "CS Team 00", foreign: "Dota Team", wantMatches: upcomingMatchLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, _ := newTestHandler(t, server)
			upcomingGamesFixture(h, time.Date(2026, 9, 8, 10, 0, 0, 0, time.UTC))
			settings := statsSettings(competition.GameCS2, competition.GameDota2)

			tapUpcoming(t, h, settings, tc.data)

			body := lastText(*calls)
			if !strings.Contains(body, tc.wanted) || strings.Contains(body, tc.foreign) {
				t.Fatalf("expected %q without %q in:\n%s", tc.wanted, tc.foreign, body)
			}
			if got := strings.Count(body, "<code>"); got != tc.wantMatches {
				t.Fatalf("listed %d matches, want %d:\n%s", got, tc.wantMatches, body)
			}
			if want := ru(t, "upcoming.title") + " · " + ru(t, tc.labelKey); !strings.HasPrefix(body, want) {
				t.Fatalf("expected the title to name the game (%q), got:\n%s", want, body)
			}
			// The title already names the game; repeating it on every
			// tournament heading would add nothing.
			if strings.Contains(body, "Major · ") || strings.Contains(body, "International · ") {
				t.Fatalf("tournament headings must not repeat the game:\n%s", body)
			}
			buttons, _ := findKeyboardButtons(*calls)
			if !slices.Equal(buttons, []string{"menu:upcoming"}) {
				t.Fatalf("expected back to lead to the picker, got %v", buttons)
			}
		})
	}
}

// One followed game's tournaments having no schedule says nothing about the
// other's, and must not read as the chat following nothing.
func TestUpcoming_GameWithoutMatchesIsAnEmptySchedule(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	cs := common.NewEventID()
	h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: cs}}}
	h.Catalog = &dataCatalog{events: map[common.EventID]competition.Event{cs: {ID: cs, Name: "CS Major", Game: competition.GameCS2}}}
	settings := statsSettings(competition.GameCS2, competition.GameDota2)

	tapUpcoming(t, h, settings, "menu:upcoming:d")

	want := ru(t, "upcoming.title") + " · " + ru(t, "game.dota2_short") + "\n\n" + ru(t, "upcoming.empty")
	if got := lastText(*calls); got != want {
		t.Fatalf("empty schedule = %q, want %q", got, want)
	}
}

func TestUpcoming_SingleGameChatSkipsThePicker(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	upcomingGamesFixture(h, time.Date(2026, 9, 8, 10, 0, 0, 0, time.UTC))
	settings := statsSettings(competition.GameCS2)

	tapUpcoming(t, h, settings, "menu:upcoming")

	body := lastText(*calls)
	if strings.Contains(body, ru(t, "upcoming.choose_game")) || !strings.Contains(body, "<code>") {
		t.Fatalf("expected the schedule straight away, got:\n%s", body)
	}
	buttons, _ := findKeyboardButtons(*calls)
	if !slices.Equal(buttons, []string{"menu:main"}) {
		t.Fatalf("expected back to lead to the menu, got %v", buttons)
	}
}

// A stale button from an old message must degrade to the picker rather than
// be refused.
func TestUpcoming_UnknownGameTokenOpensThePicker(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	upcomingGamesFixture(h, time.Date(2026, 9, 8, 10, 0, 0, 0, time.UTC))
	settings := statsSettings(competition.GameCS2, competition.GameDota2)

	tapUpcoming(t, h, settings, "menu:upcoming:x")

	if body := lastText(*calls); !strings.Contains(body, ru(t, "upcoming.choose_game")) {
		t.Fatalf("expected the picker, got %q", body)
	}
}
