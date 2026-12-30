package telegram

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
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

	tapUpcoming(t, h, settings, "g:matches")

	body := lastText(*calls)
	if !strings.Contains(body, ru(t, "upcoming.choose_game")) {
		t.Fatalf("expected a game prompt, got %q", body)
	}
	if strings.Contains(body, "<code>") {
		t.Fatalf("the picker must not list matches yet: %q", body)
	}
	buttons, _ := findKeyboardButtons(*calls)
	if want := []string{"g:matches:c", "g:matches:d", "g:home"}; !slices.Equal(buttons, want) {
		t.Fatalf("buttons = %v, want %v", buttons, want)
	}
}

func TestUpcoming_GameButtonListsOnlyThatGame(t *testing.T) {
	cases := []struct {
		name, data, labelKey string
		wanted, foreign      string
		wantMatches          int
	}{
		{name: "dota", data: "g:matches:d", labelKey: "game.dota2_short", wanted: "Dota Team", foreign: "CS Team", wantMatches: 1},
		{name: "cs2", data: "g:matches:c", labelKey: "game.cs2_short", wanted: "CS Team 00", foreign: "Dota Team", wantMatches: upcomingMatchLimit},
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
			if !slices.Equal(buttons, []string{"g:matches"}) {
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

	tapUpcoming(t, h, settings, "g:matches:d")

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

	tapUpcoming(t, h, settings, "g:matches")

	body := lastText(*calls)
	if strings.Contains(body, ru(t, "upcoming.choose_game")) || !strings.Contains(body, "<code>") {
		t.Fatalf("expected the schedule straight away, got:\n%s", body)
	}
	buttons, _ := findKeyboardButtons(*calls)
	if !slices.Equal(buttons, []string{"g:home"}) {
		t.Fatalf("expected back to lead to the menu, got %v", buttons)
	}
}

func TestUpcomingDisabledGameReturnsToCurrentSchedule(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	upcomingGamesFixture(h, time.Date(2026, 9, 8, 10, 0, 0, 0, time.UTC))
	settings := statsSettings(competition.GameCS2)
	tapUpcoming(t, h, settings, "g:matches:d")
	buttons, _ := findKeyboardButtons(*calls)
	body := lastText(*calls)
	if strings.Contains(body, "Dota Team") || !strings.Contains(body, "CS Team") || !slices.Equal(buttons, []string{"g:home"}) {
		t.Error("a stale game button did not return to the single enabled schedule")
	}
}

func TestUpcomingEmptyScheduleRespectsGrants(t *testing.T) {
	for _, tc := range []struct {
		name           string
		grant          chat.Permission
		noGames, group bool
		want           string
	}{
		{name: "member"},
		{name: "admin in shared menu", grant: chat.PermissionManageMatches, group: true},
		{name: "matches", grant: chat.PermissionManageMatches, want: "admin:targets"},
		{name: "events", grant: chat.PermissionManageEvents, want: "tour:add"},
		{name: "no games", grant: chat.PermissionManageEvents, noGames: true},
		{name: "first setup", grant: chat.PermissionManageGroupSettings, noGames: true, want: "cfg:games"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, locale := range []common.LocaleCode{common.LocaleEN, common.LocaleRU} {
				server, calls := newRecordingServer(t)
				defer server.Close()
				h, chats := newTestHandler(t, server)
				h.Targets = &fakeTargets{}
				s := statsSettings(competition.GameCS2)
				s.Locale = locale
				if tc.noGames {
					s.EnabledGames = nil
				}
				user := common.UserID{Value: 42}
				target := common.ChatID(user)
				if tc.group {
					target = s.ChatID
				}
				if tc.grant != "" {
					if err := chats.SetModeratorPermissions(t.Context(), s.ChatID, user, []chat.Permission{tc.grant}); err != nil {
						t.Fatal(err)
					}
				}
				if err := h.upcoming(t.Context(), sendTarget(target, nil), s); err != nil {
					t.Fatal(err)
				}
				buttons, _ := findKeyboardButtons(*calls)
				want := []string{"g:home"}
				if !tc.group {
					want[0] = dashboardRoute("home", s.ChatID)
				}
				if tc.want != "" {
					want = append([]string{tc.want}, want...)
				}
				if !slices.Equal(buttons, want) {
					t.Errorf("setup options: got %v, want %v", buttons, want)
				}
				if tc.want == "" && !tc.noGames && !strings.Contains(lastText(*calls), h.Texts.Get("upcoming.no_subscriptions_group", locale)) {
					t.Error("missing guidance for members")
				}
			}
		})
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

	tapUpcoming(t, h, settings, "g:matches:x")

	if body := lastText(*calls); !strings.Contains(body, ru(t, "upcoming.choose_game")) {
		t.Fatalf("expected the picker, got %q", body)
	}
}
