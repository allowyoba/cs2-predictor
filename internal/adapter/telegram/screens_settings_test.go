package telegram

import (
	"context"
	"slices"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// settingsRoutes is every destination the settings screen is responsible for
// offering. Named here rather than derived from the screen itself, so
// regrouping the keyboard can't quietly drop one: a setting that stops being
// rendered is unreachable, and nothing else in the bot links to it.
var settingsRoutes = []string{
	"cfg:games", "cfg:top_tier:on", "cfg:auto_subscribe:CS2:on",
	"cfg:notify", "cfg:timezone", "cfg:stream_language:RU", "cfg:stream_language:EN",
	"cfg:notifycat:polls", "cfg:notifycat:ai",
	"cfg:notifycat:appearance", "cfg:notifycat:experimental",
	"cfg:locale:RU", "cfg:locale:EN", "cfg:flags:on", "cfg:defer_matches:off",
	"cfg:result_size", "cfg:result_format:on", "cfg:result_lists",
	"cfg:event_table", "cfg:notification_mode", "cfg:ai_ranked:on",
	"cfg:match_updates:on", "cfg:scoring", "cfg:survey",
	"cfg:moderators", "cfg:history",
}

// Every setting stays reachable, and exactly once — a duplicate is a second
// way to reach the same screen from the same screen, which is how a keyboard
// stops being readable.
func TestSettings_OffersEverySettingExactlyOnce(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	settings := targetTestChat(t, handler, chats, common.ChatID{Value: -100})
	settings.EnabledGames = []competition.GameCode{competition.GameCS2}

	if err := handler.settingsView(context.Background(),
		sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	for _, category := range []string{"tournaments", "polls", "messages", "results", "appearance", "access", "surveys"} {
		ctx := context.WithValue(context.Background(), settingsCategoryKey{}, category)
		if err := handler.settingsView(ctx, sendTarget(settings.ChatID, nil), settings); err != nil {
			t.Fatal(err)
		}
	}
	cds, _ := findKeyboardButtons(*calls)

	for _, route := range settingsRoutes {
		got := 0
		for _, cd := range cds {
			if cd == route {
				got++
			}
		}
		if got != 1 {
			t.Fatalf("%s appears %d times on the settings screen, want exactly 1: %v", route, got, cds)
		}
	}
	if !slices.Contains(cds, "g:home") {
		t.Fatalf("the settings screen has no way back: %v", cds)
	}
}

// The groups are what make eleven settings findable rather than a wall, so
// each heading has to be rendered.
func TestSettings_GroupsTheSettingsUnderHeadings(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	settings := targetTestChat(t, handler, chats, common.ChatID{Value: -100})
	settings.EnabledGames = []competition.GameCode{competition.GameCS2}

	if err := handler.settingsView(context.Background(),
		sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	labels := allButtonLabels(*calls)
	var headings []string
	for cd, label := range labels {
		if strings.HasPrefix(cd, "cfg:section:") {
			headings = append(headings, label)
		}
	}
	if len(headings) != 7 {
		t.Fatalf("no section headings on the settings screen: %v", labels)
	}
	for _, key := range []string{
		"settings.section_tournaments", "settings.section_polls", "settings.section_messages", "settings.section_results",
		"settings.section_appearance", "settings.section_access", "settings.section_surveys",
	} {
		want := handler.Texts.Get(key, settings.Locale)
		var found bool
		for _, c := range *calls {
			if markup, ok := c["reply_markup"].(map[string]any); ok {
				if strings.Contains(renderKeyboard(markup), want) {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("the %q section is missing from the settings screen", want)
		}
	}
}

// A chat that doesn't follow Counter-Strike isn't offered a choice between
// HLTV's flags and the provider's, because HLTV has nothing to say about any
// other game.
func TestSettings_HidesTheFlagSourceWithoutCounterStrike(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	settings := targetTestChat(t, handler, chats, common.ChatID{Value: -100})
	settings.EnabledGames = []competition.GameCode{competition.GameDota2}

	if err := handler.settingsView(context.Background(),
		sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	for _, category := range []string{"tournaments", "polls", "messages", "results", "appearance", "access", "surveys"} {
		ctx := context.WithValue(context.Background(), settingsCategoryKey{}, category)
		if err := handler.settingsView(ctx, sendTarget(settings.ChatID, nil), settings); err != nil {
			t.Fatal(err)
		}
	}
	cds, _ := findKeyboardButtons(*calls)
	if slices.Contains(cds, "cfg:flags:on") {
		t.Fatalf("a Dota-only chat must not be offered the HLTV flag source: %v", cds)
	}
	// Everything else is still there.
	for _, route := range settingsRoutes {
		if route == "cfg:flags:on" {
			continue
		}
		if route == "cfg:auto_subscribe:CS2:on" {
			route = "cfg:auto_subscribe:DOTA2:on"
		}
		if !slices.Contains(cds, route) {
			t.Fatalf("%s disappeared along with the flag source: %v", route, cds)
		}
	}
}

// renderKeyboard flattens a keyboard to its text, for asserting on labels
// that aren't tied to a unique callback.
func renderKeyboard(markup map[string]any) string {
	var b strings.Builder
	rows, _ := markup["inline_keyboard"].([]any)
	for _, row := range rows {
		for _, btn := range row.([]any) {
			if m, ok := btn.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					b.WriteString(text + "\n")
				}
			}
		}
	}
	return b.String()
}

func TestSettingsCategoryBackStaysInItsBranch(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	settings := targetTestChat(t, handler, chats, common.ChatID{Value: -100})
	ctx := context.WithValue(context.Background(), settingsCategoryKey{}, "messages")
	if err := handler.timezoneView(ctx, sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	data, _ := findKeyboardButtons(*calls)
	if !slices.Contains(data, "cfg:section:messages") || slices.Contains(data, "cfg:root") {
		t.Fatalf("wrong picker parent %v", data)
	}
	*calls = nil
	if err := handler.settingsView(ctx, sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	data, _ = findKeyboardButtons(*calls)
	if !slices.Contains(data, "cfg:root") || slices.Contains(data, "cfg:games") {
		t.Fatalf("wrong section %v", data)
	}
}

func TestGroupLanguageButtonsAreIdempotent(t *testing.T) {
	h, log, s, calls := setupHistoryTest(t)
	for i, data := range []string{"cfg:locale:EN", "cfg:stream_language:EN", "cfg:locale:RU", "cfg:stream_language:RU"} {
		for range 2 {
			*calls = nil
			if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
				t.Fatal(err)
			}
			if len(log.recorded) != i+1 || !strings.HasPrefix(allButtonLabels(*calls)[data], "✓ ") {
				t.Fatalf("language selection not stable for %s", data)
			}
		}
	}
}

func TestRetiredGroupSwitchesCannotMutateSettings(t *testing.T) {
	h, log, s, _ := setupHistoryTest(t)
	for _, data := range []string{"cfg:locale", "cfg:stream_language", "cfg:games:toggle:CS2"} {
		answered, err := h.routeCallback(t.Context(), dmCallback(data), s, data)
		if err != nil || !answered {
			t.Fatal("old switch did not expire")
		}
	}
	current, err := h.Chats.Find(t.Context(), s.ChatID)
	if err != nil || len(log.recorded) != 0 || current.Locale != s.Locale || current.StreamLanguage != s.StreamLanguage || current.GameEnabled(competition.GameCS2) {
		t.Fatal("expired switch mutated settings")
	}
}
