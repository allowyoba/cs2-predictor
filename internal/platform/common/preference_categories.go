package common

var ChatPreferenceCategories = []string{"polls", "ai", "matches", "tournaments", "standings", "appearance", "experimental", "holidays"}
var PersonalPreferenceCategories = []string{"matches", "tournaments"}
var OperatorPreferenceCategories = []string{"operations", "delivery", "membership", "releases"}

func PreferenceCategory(scope NotifyScope, kind string) string {
	switch scope {
	case ScopeUser:
		if NotificationKind(kind) == NotifyEventRecaps {
			return "tournaments"
		}
		return "matches"
	case ScopeOperator:
		return operatorPreferenceCategory(AdminAlertKind(kind))
	default:
		return chatPreferenceCategory(ChatNotificationKind(kind))
	}
}
func chatPreferenceCategory(kind ChatNotificationKind) string {
	switch kind {
	case ChatPinPolls, ChatHidePollResults, ChatPollMedia, ChatOddsInfo, ChatOddsMissing:
		return "polls"
	case ChatAIParticipant:
		return "ai"
	case ChatNotifyStreams:
		return "matches"
	case ChatNotifyNewEvents, ChatNotifyEventEve, ChatNotifyEventFinished, ChatNotifyTargetCrossSell:
		return "tournaments"
	case ChatNotifyDigests, ChatNotifyMilestones, ChatPlayerYear:
		return "standings"
	case ChatHolidayNewYear, ChatHolidayChristmas, ChatHolidayVictoryDay:
		return "holidays"
	case ChatVisualCards, ChatWidgetMotion:
		return "appearance"
	case ChatWidgets, ChatModelOdds, ChatMarketOdds, ChatMarketLate:
		return "experimental"
	default:
		return ""
	}
}
func operatorPreferenceCategory(kind AdminAlertKind) string {
	switch AlertSwitch(kind) {
	case AdminAlertRelease:
		return "releases"
	case AdminAlertChatMembership:
		return "membership"
	case AdminAlertProviderDown, AdminAlertHostPressure:
		return "operations"
	case AdminAlertWebhookBroken, AdminAlertDeadLetters:
		return "delivery"
	default:
		return ""
	}
}
