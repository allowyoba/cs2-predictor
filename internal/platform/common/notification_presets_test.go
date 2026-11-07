package common

import "testing"

func TestNotificationPresetsPreservePollOptions(t *testing.T) {
	for _, name := range []string{"minimal", "basic", "all"} {
		preset := NotificationPreset(name)
		if preset == nil || !preset[string(ChatPlayerYear)] {
			t.Fatalf("annual default missing in %s", name)
		}
		for _, kind := range []ChatNotificationKind{ChatPinPolls, ChatHidePollResults, ChatPollMedia} {
			if _, exists := preset[string(kind)]; exists {
				t.Fatalf("preset changes poll behavior %s", kind)
			}
		}
		if NotificationPresetName(preset) != name {
			t.Fatalf("preset not recognized %s", name)
		}
		preset[string(ChatPlayerYear)] = false
		if NotificationPresetName(preset) != "custom" {
			t.Fatal("manual choice not marked custom")
		}
	}
	if NotificationPreset("unknown") != nil {
		t.Fatal("unknown preset accepted")
	}
}

func TestPresetsNeverEnablePresentationExperiments(t *testing.T) {
	for _, name := range []string{"minimal", "basic", "all"} {
		for _, kind := range []ChatNotificationKind{ChatAIParticipant, ChatVisualCards, ChatWidgets, ChatWidgetMotion, ChatPollMedia} {
			if _, exists := NotificationPreset(name)[string(kind)]; exists {
				t.Fatalf("preset %s overwrites %s", name, kind)
			}
			if ChatNotificationEnabled(nil, kind) {
				t.Fatalf("%s defaults on", kind)
			}
		}
	}
}
