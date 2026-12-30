package subscription

import (
	"context"
	"cybersport-predictor/internal/platform/common"
)

type FollowMode string

const (
	OfferAndMatches FollowMode = "OFFER_AND_MATCHES"
	MatchesOnly     FollowMode = "MATCHES_ONLY"
)

func (s TargetSubscription) OffersTournaments() bool { return s.Mode != MatchesOnly }

// Match records capture which subscriptions included a match before roster transfers.
type FeedRepository interface {
	CandidateEventIDs(ctx context.Context) ([]common.EventID, error)
	FollowersForMatch(ctx context.Context, matchID common.MatchID) ([]TargetSubscription, error)
	RecordFollowMatch(ctx context.Context, sub TargetSubscription, matchID common.MatchID) error
}
