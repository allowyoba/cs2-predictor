// Package chat holds chat settings, per-event topic overrides, moderator
// management, and the Telegram-membership-aware authorization rules. Split
// across three files by responsibility: chat.go (this file) has settings
// persistence and the shared Repository port, moderator.go has the
// moderator/permission model, and authorization.go has the
// Telegram-membership-aware AuthorizationService.
package chat

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type EventTableMode int16

const (
	EventTableDefault EventTableMode = iota
	EventTableFull
	EventTableTopFive
	EventTableCompact
)

func (m EventTableMode) Valid() bool { return m >= EventTableDefault && m <= EventTableCompact }

type ResultListVisibility int16

const (
	ResultListsOpen ResultListVisibility = iota
	ResultListsHidden
	ResultListsMajorFinalOpen
)

// Settings mirrors ChatSettings: locale defaults to RU, timezone defaults to
// "Europe/Moscow" (not UTC) — that default drives leaderboard period
// bucketing whenever a chat hasn't set its own timezone.
type ManagedChatSummary struct {
	ChatID common.ChatID
	Title  string
}

type Settings struct {
	NotificationMode      NotificationMode
	ChatID                common.ChatID
	Title                 string
	Locale                common.LocaleCode
	Timezone              string // IANA zone name, e.g. "Europe/Moscow"
	DefaultTopicID        *int64
	Active                bool
	ResultLeaderboardSize int
	ResultPlainText       bool
	ResultListVisibility  ResultListVisibility
	EventTableMode        EventTableMode
	PointsMode            competition.PointsMode
	ExactTiebreak         bool
	QuietSilent           bool
	// DefaultTopTierOnly makes "/events <query>" behave as if "top "/"топ "
	// had been typed, without needing to type it every time — a manager
	// toggles it from the settings menu. An explicit "top"/"топ" or
	// "all"/"все" prefix on a given search still overrides it for that one
	// search.
	DefaultTopTierOnly bool
	// PublishMatchesImmediately bypasses the default day-before publication window.
	PublishMatchesImmediately bool
	MatchUpdatesImmediate     bool
	AIBenchmarkRanked         bool
	// AutoSubscribeGames lists the games whose newly discovered S/A tier
	// tournaments this chat joins immediately, instead of only being
	// offered them via the proactive big-event-discovered notification —
	// see CompetitionSynchronization.announceBigEvent. Per game, because a
	// chat can follow one game closely enough to want everything in it and
	// still pick its other games' tournaments by hand. Read-only here;
	// change it via Repository.SetAutoSubscribeGame, not Save.
	AutoSubscribeGames []competition.GameCode
	// QuietFromMinute/QuietToMinute bound the chat's quiet hours as
	// minutes since local midnight; nil on both means the chat hasn't set
	// any. A window may wrap past midnight (22:00–08:00), which is the
	// shape almost every chat that sets one wants — read it
	// through IsQuiet/QuietUntil rather than comparing the fields.
	QuietFromMinute *int
	QuietToMinute   *int
	// PreferHLTVFlags switches Counter-Strike country flags to HLTV's own
	// answer where it has one. Off by default, for the same reason as the
	// crests: the match provider covers every game and every team, HLTV's
	// ranking covers thirty Counter-Strike ones. HLTV decides a team's
	// country from its roster rather than from where the organisation is
	// registered, which is what a flag beside a team name is meant to say.
	PreferHLTVFlags bool
	// StreamLanguage is the language this chat wants match broadcasts in.
	// Empty — the default — means "follow the bot's language"; resolve it
	// through StreamLocale rather than reading it directly.
	StreamLanguage common.LocaleCode
	// EnabledGames lists the games this chat wants events/polls for — empty
	// for a chat that hasn't turned any on yet (the default for every new
	// chat; see chat_enabled_game's migration for why existing chats were
	// backfilled with CS2 instead). Read-only here; change it via
	// Repository.SetEnabledGames, not Save.
	EnabledGames []competition.GameCode
}

// GameEnabled reports whether this chat wants game's events/polls — the
// gate CompetitionSynchronization applies before offering or auto-
// subscribing a chat to an event, and the search screen applies before
// showing one at all.
func (s Settings) GameEnabled(game competition.GameCode) bool {
	for _, g := range s.EnabledGames {
		if g == game {
			return true
		}
	}
	return false
}

// AutoSubscribesTo reports whether a newly discovered top-tier tournament
// of this game should be joined outright rather than offered. A game the
// chat no longer follows never qualifies, whatever the stored flag says.
func (s Settings) AutoSubscribesTo(game competition.GameCode) bool {
	if !s.GameEnabled(game) {
		return false
	}
	for _, g := range s.AutoSubscribeGames {
		if g == game {
			return true
		}
	}
	return false
}

func (s Settings) SilentAt(now time.Time) bool {
	if !s.QuietSilent {
		return false
	}
	_, quiet := s.QuietUntil(now)
	return quiet
}

// QuietHoursSet reports whether this chat has a window at all.
func (s Settings) QuietHoursSet() bool {
	return s.QuietFromMinute != nil && s.QuietToMinute != nil
}

// QuietUntil answers the only question the delivery path asks: may this
// chat be posted to right now, and if not, when may it be.
//
// The message is held, never dropped. A chat that asked for silence
// overnight still wants its tournament announcement — at breakfast, not at
// three in the morning — and a notification quietly discarded is a bug
// nobody can see.
//
// An empty window (from == to) is treated as no window rather than as
// silence forever: the latter would mean a chat could mute itself
// permanently by tapping the same hour twice.
func (s Settings) QuietUntil(now time.Time) (time.Time, bool) {
	if !s.QuietHoursSet() || *s.QuietFromMinute == *s.QuietToMinute {
		return time.Time{}, false
	}
	local := now.In(ZoneOrDefault(s.Timezone))
	minute := local.Hour()*60 + local.Minute()
	from, to := *s.QuietFromMinute, *s.QuietToMinute

	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
	end := midnight.Add(time.Duration(to) * time.Minute)
	if from < to {
		// An ordinary window inside one day, e.g. 01:00–08:00.
		if minute < from || minute >= to {
			return time.Time{}, false
		}
		return end, true
	}
	// A window that wraps past midnight, e.g. 23:00–08:00: before the end
	// it is still last night's window, after the start it is tonight's and
	// ends tomorrow morning.
	switch {
	case minute < to:
		return end, true
	case minute >= from:
		return end.AddDate(0, 0, 1), true
	default:
		return time.Time{}, false
	}
}

// StreamLocale resolves which language's broadcast to link for this chat,
// falling back to its UI language while StreamLanguage is unset.
func (s Settings) StreamLocale() common.LocaleCode {
	if s.StreamLanguage == common.LocaleRU || s.StreamLanguage == common.LocaleEN {
		return s.StreamLanguage
	}
	return s.Locale
}

// DefaultTimezone is the fallback IANA zone for a chat that hasn't set one.
const DefaultTimezone = "Europe/Moscow"

// ZoneOrDefault resolves an IANA zone name to a *time.Location, falling back
// to DefaultTimezone (and finally UTC) if name is empty or doesn't parse —
// the one shared implementation of that fallback chain, used everywhere a
// chat's stored timezone string needs to become a usable *time.Location.
//
// name is checked for emptiness explicitly rather than left to
// time.LoadLocation: an empty string is a documented special case there
// that resolves straight to UTC, which would skip DefaultTimezone
// entirely for a chat that has no timezone set yet.
func ZoneOrDefault(name string) *time.Location {
	if name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	if loc, err := time.LoadLocation(DefaultTimezone); err == nil {
		return loc
	}
	return time.UTC
}

type EventTopic struct {
	ChatID  common.ChatID
	EventID common.EventID
	TopicID int64
}

// ActiveChatLister is the narrow view scheduled chat-wide reports need:
// just ListActive. DigestScheduler and CompetitionSynchronization declare
// it as their field type instead of depending on the full Repository.
type ActiveChatLister interface {
	ListActive(ctx context.Context) ([]Settings, error)
}

// Repository is the chat-settings persistence port. Everything the admin
// surface depends on lives here rather than in optional
// extensions asserted at runtime: a missing method is then a compile
// error, not a screen that silently renders empty.
type Repository interface {
	Find(ctx context.Context, chatID common.ChatID) (*Settings, error)
	Save(ctx context.Context, settings Settings) (Settings, error)
	// SetEnabledGames replaces the chat's whole EnabledGames set — mirrors
	// SetModeratorPermissions's replace-the-set semantics rather than
	// living on Save, which never otherwise touches a satellite table.
	SetEnabledGames(ctx context.Context, chatID common.ChatID, games []competition.GameCode) error
	// SetAutoSubscribeGame turns auto-subscription on or off for one game
	// the chat follows — one game at a time rather than a set, because
	// that is exactly how the settings screen changes it, and a
	// replace-the-set call would make two managers toggling two different
	// games race each other into losing one of the changes.
	SetAutoSubscribeGame(ctx context.Context, chatID common.ChatID, game competition.GameCode, enabled bool) error
	// MigrateChatID renames a chat's id everywhere at once (via ON UPDATE
	// CASCADE on every foreign key referencing it) — Telegram permanently
	// renumbers a group's id when it's upgraded to a supergroup, announced
	// by a "migrate_to_chat_id" service message. Without this, the bot
	// would create a second, parallel row for the new id instead of
	// continuing the same chat's history, and the same group would appear
	// twice in the "chats you manage" list. A no-op if oldID has no row.
	MigrateChatID(ctx context.Context, oldID, newID common.ChatID) error

	IsModerator(ctx context.Context, chatID common.ChatID, userID common.UserID) (bool, error)
	AddModerator(ctx context.Context, moderator Moderator) error
	RemoveModerator(ctx context.Context, chatID common.ChatID, userID common.UserID) error
	ListModerators(ctx context.Context, chatID common.ChatID) ([]ModeratorInfo, error)
	// ModeratorPermissions returns the permissions granted to userID in
	// chatID, or nil if they aren't a moderator there at all — the read
	// side AuthorizationService.HasPermission checks on every gated action.
	ModeratorPermissions(ctx context.Context, chatID common.ChatID, userID common.UserID) ([]Permission, error)
	// SetModeratorPermissions replaces the full permission set for an
	// already-appointed moderator. Calling it for someone who isn't a
	// moderator is a no-op.
	SetModeratorPermissions(ctx context.Context, chatID common.ChatID, userID common.UserID, permissions []Permission) error
	// UserProfile resolves a display name/username pair for userID from the
	// shared telegram_user table, used to label assignment candidates and
	// invitation acceptors without a full ModeratorInfo. Returns nil if the
	// bot has never seen this user.
	UserProfile(ctx context.Context, userID common.UserID) (*UserProfile, error)
	// UserProfiles is UserProfile's batched sibling — one round trip to
	// label a whole list of candidates (e.g. a chat's recent poll
	// participants) instead of one query per person. A userID with no
	// cached profile is absent from the result map.
	UserProfiles(ctx context.Context, userIDs []common.UserID) (map[common.UserID]UserProfile, error)

	EventTopic(ctx context.Context, chatID common.ChatID, eventID common.EventID) (*int64, error)
	SaveEventTopic(ctx context.Context, topic EventTopic) error
	ClearEventTopic(ctx context.Context, chatID common.ChatID, eventID common.EventID) error

	// RecordManaged best-effort notes that a user just passed a
	// manager/admin check for a chat; ManagedChats reads it back, most
	// recently confirmed first, to populate the DM chat picker. Entries can
	// be stale (rights may have been revoked since), so callers still
	// re-verify live via AuthorizationService before acting on a choice.
	RecordManaged(ctx context.Context, chatID common.ChatID, userID common.UserID) error
	ManagedChats(ctx context.Context, userID common.UserID) ([]Settings, error)
	HasManagedChat(ctx context.Context, userID common.UserID) (bool, error)
	ManagedChatSummaries(ctx context.Context, userID common.UserID) ([]ManagedChatSummary, error)

	// The DM session is the fallback "which chat am I managing" for DM text
	// commands. Button-driven actions carry their chat in the callback data
	// itself and don't consult it — see targetManagedChat.
	SetDMSession(ctx context.Context, userID common.UserID, chatID common.ChatID) error
	// DMSession returns (nil, nil) when no session is set.
	DMSession(ctx context.Context, userID common.UserID) (*common.ChatID, error)
	ClearDMSession(ctx context.Context, userID common.UserID) error

	// UserLocale returns the user's own UI language for private chats, or
	// nil if they've never chosen one (group chats keep their own,
	// independent setting on Settings).
	UserLocale(ctx context.Context, userID common.UserID) (*common.LocaleCode, error)
	SetUserLocale(ctx context.Context, userID common.UserID, locale common.LocaleCode) error
	// UserTimezone returns the person's own timezone for everything shown
	// in their private chat, or nil when they have never chosen one — in
	// which case the caller falls back to the chat's zone, which is what
	// every private screen used before this existed.
	UserTimezone(ctx context.Context, userID common.UserID) (*string, error)
	SetUserTimezone(ctx context.Context, userID common.UserID, timezone string) error

	// SetDMReachable records whether the bot may message this user
	// privately. Telegram forbids a bot's first message to someone who has
	// never started a chat with it, so this is how the confirmation fan-out
	// knows in advance who it can reach; FilterDMReachable narrows
	// a candidate list to those users in one round trip.
	SetDMReachable(ctx context.Context, userID common.UserID, reachable bool) error
	FilterDMReachable(ctx context.Context, userIDs []common.UserID) ([]common.UserID, error)

	// Nickname returns the name a user has chosen for themselves on
	// leaderboards and result lists, or nil if they have never set one;
	// callers then fall back to the Telegram-sourced display_name. It is
	// a separate column from display_name because that column is
	// refreshed from the live Telegram profile on every vote (see
	// PredictionRepository.SaveVote), and a nickname needs to survive
	// that refresh.
	Nickname(ctx context.Context, userID common.UserID) (*string, error)
	// SetNickname stores the chosen name; an empty string clears it back
	// to the Telegram-sourced default.
	SetNickname(ctx context.Context, userID common.UserID, nickname string) error
}

// UserProfile is the minimal, best-effort identity the bot has cached for a
// Telegram user from prior interactions.
type UserProfile struct {
	UserID      common.UserID
	Username    string
	DisplayName string
}
