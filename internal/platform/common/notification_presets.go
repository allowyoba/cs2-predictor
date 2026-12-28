package common

func NotificationPreset(name string) map[string]bool {
	if name != "minimal" && name != "basic" && name != "all" {
		return nil
	}
	out := map[string]bool{}
	for _, kind := range ChatNotificationKinds {
		switch kind {
		case ChatModelOdds, ChatMarketOdds, ChatMarketLate, ChatOddsInfo, ChatOddsMissing, ChatAIParticipant, ChatPinPolls, ChatHidePollResults, ChatPollMedia, ChatVisualCards, ChatWidgets, ChatWidgetMotion, ChatHolidayNewYear, ChatHolidayChristmas, ChatHolidayVictoryDay:
			continue
		}
		out[string(kind)] = name == "all" || kind == ChatPlayerYear
		if name == "basic" && (kind == ChatNotifyEventFinished || kind == ChatNotifyDigests || kind == ChatNotifyMilestones) {
			out[string(kind)] = true
		}
	}
	return out
}
func NotificationPresetName(prefs map[string]bool) string {
	for _, name := range []string{"minimal", "basic", "all"} {
		match := true
		for kind, on := range NotificationPreset(name) {
			if ChatNotificationEnabled(prefs, ChatNotificationKind(kind)) != on {
				match = false
				break
			}
		}
		if match {
			return name
		}
	}
	return "custom"
}
