package common

import "testing"

func TestHolidayGreetingsRequireSeparateOptIns(t *testing.T) {
	for _, kind := range []ChatNotificationKind{ChatHolidayNewYear, ChatHolidayChristmas, ChatHolidayVictoryDay} {
		if !KnownChatNotification(kind) || PreferenceCategory(ScopeChat, string(kind)) != "holidays" || ChatNotificationEnabled(nil, kind) {
			t.Fatalf("invalid holiday defaults: %s", kind)
		}
		for _, preset := range []string{"minimal", "basic", "all"} {
			if _, present := NotificationPreset(preset)[string(kind)]; present {
				t.Fatalf("preset %s overwrites holiday opt-in %s", preset, kind)
			}
		}
	}
}
