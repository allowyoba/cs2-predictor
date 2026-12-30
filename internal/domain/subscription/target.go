package subscription

import (
	"context"
	"time"

	"cybersport-predictor/internal/platform/common"
)

// TargetKind distinguishes a team subscription from a player subscription.
// Both follow the same shape (a chat, a target, an active flag) so they
// share one table and one repository rather than two near-identical ones.
type TargetKind string

const (
	TargetTeam   TargetKind = "TEAM"
	TargetPlayer TargetKind = "PLAYER"
)

// TargetSubscription is a chat's subscription to a team or player, across
// whatever tournaments that team/player plays in — unlike EventSubscription
// it isn't scoped to one event. TargetID is a common.TeamID.Value for
// TargetTeam and common.PlayerID.Value for TargetPlayer.
type TargetSubscription struct {
	ChatID       common.ChatID
	Kind         TargetKind
	TargetID     string
	TargetName   string
	SubscribedAt time.Time
	Active       bool
	Mode         FollowMode
}

// TargetRepository is the persistence port for team/player subscriptions,
// separate from Repository (tournament subscriptions) since the two are
// independent concerns that only meet in the scoping logic below.
type TargetRepository interface {
	SubscribeTarget(ctx context.Context, s TargetSubscription) (TargetSubscription, error)
	UnsubscribeTarget(ctx context.Context, chatID common.ChatID, kind TargetKind, targetID string) error
	TargetSubscriptions(ctx context.Context, chatID common.ChatID) ([]TargetSubscription, error)
	// SubscribersOf returns the active subscriptions to the given
	// team/player — the counterpart of Repository.SubscribedChats, used to
	// fan out team/player-scoped notifications and cross-sell prompts.
	//
	// The whole subscription rather than just its ChatID: the fan-out has to
	// name the team in the message it sends, and each chat's own row already
	// carries the name it followed. Returning ids alone is what left the
	// cross-sell prompt rendering a bare UUID at people.
	SubscribersOf(ctx context.Context, kind TargetKind, targetID string) ([]TargetSubscription, error)
}

type TargetModeRepository interface {
	SetTargetMode(context.Context, common.ChatID, TargetKind, string, FollowMode) (*TargetSubscription, error)
}

// CrossSellOffer records that a chat has already been offered a one-tap
// tournament-subscribe prompt for a given tournament, discovered through a
// given team/player subscription — so the offer fires once per
// (chat, tournament, target) rather than every time new matches sync in.
type CrossSellOffer struct {
	ChatID     common.ChatID
	EventID    common.EventID
	Kind       TargetKind
	TargetID   string
	OfferedAt  time.Time
	Dismissed  bool
	Subscribed bool
}

// CrossSellRepository tracks which cross-sell offers have already been
// made, so the notification path (which reuses notification_prefs.go's
// switchboard for the on/off gate) can dedupe.
type CrossSellRepository interface {
	// RecordOffer inserts the offer if one doesn't already exist for this
	// (chat, event, kind, target) and reports whether it is new — the
	// caller only sends the Telegram prompt when it is.
	RecordOffer(ctx context.Context, o CrossSellOffer) (isNew bool, err error)
	MarkDismissed(ctx context.Context, chatID common.ChatID, eventID common.EventID) error
	MarkSubscribed(ctx context.Context, chatID common.ChatID, eventID common.EventID) error
}
