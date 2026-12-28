package common

import "context"

// Membership alerts default to on; other proactive messages need an opt-in.
// Replies to commands aren't covered by these switches.

// NotifyScope says whose switch it is. The values reach SQL as a checked
// column, so they must stay stable.
type NotifyScope string

const (
	// ScopeChat is a switch a chat's managers set, covering what the bot
	// posts into that room.
	ScopeChat NotifyScope = "chat"
	// ScopeUser is a switch a person sets for their own DM.
	ScopeUser NotifyScope = "user"
	// ScopeOperator is a switch for one of the bot's own administrator
	// chats, covering the operational alerts sent there.
	ScopeOperator NotifyScope = "operator"
)

// ChatNotificationKind names something the bot posts into a group.
type ChatNotificationKind string

const (
	// ChatNotifyDigests covers the monthly and annual leaderboard posts.
	ChatNotifyDigests ChatNotificationKind = "digests"
	ChatPlayerYear    ChatNotificationKind = "player_of_year"
	// ChatNotifyEventFinished is the tournament's closing recap with its
	// final standings and nominations.
	ChatNotifyEventFinished ChatNotificationKind = "event_finished"
	// ChatNotifyEventEve is the "this tournament starts tomorrow" note.
	ChatNotifyEventEve ChatNotificationKind = "event_eve"
	// ChatNotifyNewEvents covers both halves of tournament discovery: the
	// offer to join a newly found top-tier event, and the note that the
	// chat was joined to one automatically.
	ChatNotifyNewEvents ChatNotificationKind = "new_events"
	// ChatNotifyStreams is the broadcast link a closing poll can post.
	ChatNotifyStreams ChatNotificationKind = "streams"
	// ChatPinPolls keeps polls pinned until the match result or cancellation.
	ChatVisualCards     ChatNotificationKind = "visual_cards"
	ChatWidgets         ChatNotificationKind = "widgets"
	ChatWidgetMotion    ChatNotificationKind = "widget_motion"
	ChatPinPolls        ChatNotificationKind = "pin_polls"
	ChatHidePollResults ChatNotificationKind = "hide_poll_results"
	ChatPollMedia       ChatNotificationKind = "poll_media"
	ChatOddsInfo        ChatNotificationKind = "odds_info"
	ChatOddsMissing     ChatNotificationKind = "odds_missing"
	ChatAIParticipant   ChatNotificationKind = "ai_participant"
	ChatModelOdds       ChatNotificationKind = "model_odds"
	ChatMarketOdds      ChatNotificationKind = "market_odds"
	ChatMarketLate      ChatNotificationKind = "market_late"
	// ChatNotifyMilestones is the congratulation when somebody in the room
	// passes a round number of exactly-right predictions.
	ChatNotifyMilestones ChatNotificationKind = "milestones"
	// ChatNotifyTargetCrossSell is the one-tap "this team/player you
	// follow is playing in a tournament you're not subscribed to yet"
	// offer. Reuses this same switchboard rather than a parallel
	// notification path, same as every other proactive message here.
	ChatNotifyTargetCrossSell ChatNotificationKind = "target_cross_sell"
	ChatHolidayNewYear        ChatNotificationKind = "holiday_new_year"
	ChatHolidayChristmas      ChatNotificationKind = "holiday_christmas"
	ChatHolidayVictoryDay     ChatNotificationKind = "holiday_victory_day"
)

// ChatNotificationKinds is the catalogue, in the order the settings screen
// shows it. A slice rather than a map so the switches never swap places.
var ChatNotificationKinds = []ChatNotificationKind{
	ChatNotifyNewEvents,
	ChatNotifyEventEve,
	ChatNotifyEventFinished,
	ChatNotifyDigests,
	ChatPlayerYear,
	ChatNotifyStreams,
	ChatPinPolls,
	ChatVisualCards,
	ChatWidgets,
	ChatWidgetMotion,
	ChatHidePollResults,
	ChatPollMedia,
	ChatOddsInfo,
	ChatOddsMissing,
	ChatAIParticipant,
	ChatModelOdds,
	ChatMarketOdds,
	ChatMarketLate,
	ChatNotifyMilestones,
	ChatNotifyTargetCrossSell,
	ChatHolidayNewYear,
	ChatHolidayChristmas,
	ChatHolidayVictoryDay,
}

// KnownChatNotification reports whether kind is one of the catalogue's,
// which is what keeps a callback payload from reaching the store.
func KnownChatNotification(kind ChatNotificationKind) bool {
	for _, known := range ChatNotificationKinds {
		if known == kind {
			return true
		}
	}
	return false
}

// AdminAlertKinds is the operator catalogue. The recovery notices aren't
// separately switchable: an alert you can turn on without its "it is over
// again" counterpart is a worse alert, not a more configurable one — so
// each pair travels under the kind that opens it.
var AdminAlertKinds = []AdminAlertKind{
	AdminAlertRelease,
	AdminAlertChatMembership,
	AdminAlertProviderDown,
	AdminAlertWebhookBroken,
	AdminAlertDeadLetters,
	AdminAlertHostPressure,
}

// AlertSwitch is the kind an alert is filed under: the closing half of a
// pair asks about the kind that opened it.
func AlertSwitch(kind AdminAlertKind) AdminAlertKind {
	switch kind {
	case AdminAlertProviderRecovered:
		return AdminAlertProviderDown
	case AdminAlertWebhookRecovered:
		return AdminAlertWebhookBroken
	case AdminAlertHostRecovered:
		return AdminAlertHostPressure
	default:
		return kind
	}
}

// KnownAdminAlert reports whether kind has a switch of its own.
func KnownAdminAlert(kind AdminAlertKind) bool {
	for _, known := range AdminAlertKinds {
		if known == kind {
			return true
		}
	}
	return false
}

// NotifySwitchboard stores explicit choices. Membership alerts apply their
// default through OperatorAlertEnabled, so an explicit false stays muted.
type NotifySwitchboard interface {
	// NotifyEnabled applies chat defaults. Personal switches stay opt-in.
	NotifyEnabled(ctx context.Context, scope NotifyScope, subject int64, kind string) (bool, error)
	// NotifySettings returns explicit choices, including disabled switches.
	NotifySettings(ctx context.Context, scope NotifyScope, subject int64) (map[string]bool, error)
	// SetNotifyEnabled writes one switch.
	SetNotifyEnabled(ctx context.Context, scope NotifyScope, subject int64, kind string, on bool) error
	// NotifySubjects narrows candidates to those with kind on — the fan-out
	// question, asked once per batch instead of once per recipient.
	NotifySubjects(ctx context.Context, scope NotifyScope, kind string, candidates []int64) ([]int64, error)
}

// OperatorAlertEnabled keeps the requested membership default in one place.
func OperatorAlertEnabled(prefs map[string]bool, kind AdminAlertKind) bool {
	if on, exists := prefs[string(AlertSwitch(kind))]; exists {
		return on
	}
	return kind == AdminAlertChatMembership
}

// ChatNotificationEnabled applies defaults without overwriting an explicit choice.
func ChatNotificationEnabled(prefs map[string]bool, kind ChatNotificationKind) bool {
	if on, exists := prefs[string(kind)]; exists {
		return on
	}
	return kind == ChatPlayerYear || kind == ChatVisualCards || kind == ChatPollMedia
}

type SubscriptionOverview struct {
	Origin    string
	NextMatch string
	Polls     []SubscriptionPoll
}
type SubscriptionPoll struct {
	First     string
	Second    string
	MessageID int64
	TopicID   *int64
}

// An explicit poll format takes precedence over legacy notification switches.
func ConfiguredPollMedia(ctx context.Context, source any, id ChatID, prefs map[string]bool) (string, error) {
	if modes, ok := source.(interface {
		PollMediaMode(context.Context, ChatID) (string, error)
	}); ok {
		if mode, err := modes.PollMediaMode(ctx, id); err != nil || mode != "" {
			return mode, err
		}
	}
	if !ChatNotificationEnabled(prefs, ChatPollMedia) {
		return "NONE", nil
	}
	if prefs[string(ChatWidgetMotion)] && prefs[string(ChatPollMedia)] {
		return "ANIMATION", nil
	}
	return "PHOTO", nil
}
