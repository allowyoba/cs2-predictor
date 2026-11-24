package common

import (
	"slices"
	"testing"
)

func TestEveryPreferenceBelongsToItsAudienceCategory(t *testing.T) {
	for _, kind := range ChatNotificationKinds {
		if !slices.Contains(ChatPreferenceCategories, PreferenceCategory(ScopeChat, string(kind))) {
			t.Fatalf("uncategorized chat preference %s", kind)
		}
	}
	for _, kind := range PersonalNotificationKinds {
		if !slices.Contains(PersonalPreferenceCategories, PreferenceCategory(ScopeUser, string(kind))) {
			t.Fatalf("uncategorized personal preference %s", kind)
		}
	}
	for _, kind := range AdminAlertKinds {
		if !slices.Contains(OperatorPreferenceCategories, PreferenceCategory(ScopeOperator, string(kind))) {
			t.Fatalf("uncategorized operator preference %s", kind)
		}
	}
	if ChatNotificationEnabled(nil, ChatOddsMissing) {
		t.Fatal("Missing odds notices must default off")
	}
	for _, preset := range []string{"minimal", "basic", "all"} {
		if _, exists := NotificationPreset(preset)[string(ChatOddsMissing)]; exists {
			t.Fatal("notification preset modifies missing odds notices")
		}
	}
}
