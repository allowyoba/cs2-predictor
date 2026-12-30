package scoring

import (
	"context"
	"fmt"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type Service struct {
	predictions prediction.Repository
	repo        Repository
	clock       common.Clock
}

func NewService(predictions prediction.Repository, repo Repository, clock common.Clock) *Service {
	return &Service{predictions: predictions, repo: repo, clock: clock}
}

func (s *Service) Settle(ctx context.Context, event competition.Event, match competition.Match, poll prediction.Poll) ([]Award, error) {
	awards, _, err := s.SettleWithVotes(ctx, event, match, poll)
	return awards, err
}

// SettleWithVotes returns the exact snapshot used for scoring, including misses.
func (s *Service) SettleWithVotes(ctx context.Context, _ competition.Event, match competition.Match, poll prediction.Poll) ([]Award, []prediction.Vote, error) {
	if match.Score == nil {
		return nil, nil, fmt.Errorf("finished match must have a score")
	}
	actual := realignToPollTeamOrder(*match.Score, match, poll)

	var startedAt = match.ActualStartedAt
	if startedAt == nil {
		startedAt = match.ScheduledAt
	}
	if startedAt == nil {
		return nil, nil, fmt.Errorf("match start is required")
	}

	votes, err := s.predictions.Votes(ctx, poll.ID)
	if err != nil {
		return nil, nil, err
	}

	now := s.clock.Now()
	options := make(map[int]competition.MatchScore, len(poll.Options))
	for _, opt := range poll.Options {
		options[opt.Index] = opt.Score
	}
	var awards []Award
	for _, vote := range votes {
		predicted, found := options[vote.OptionIndex]
		if !found {
			continue
		}
		points, kind, ok := CalculateWithMode(predicted, actual, match.Format, poll.PointsMode)
		if !ok {
			continue
		}
		awards = append(awards, Award{
			PollID: poll.ID, UserID: vote.UserID,
			Points: points, Kind: kind, AwardedAt: now,
		})
	}

	if err := s.repo.ReplaceAwards(ctx, poll.ID, awards); err != nil {
		return nil, nil, err
	}
	return awards, votes, nil
}

// realignToPollTeamOrder corrects for a team order that drifted between
// this poll's creation and now: poll.Options was built from
// match.FirstTeam/SecondTeam at creation time, but that's not guaranteed to
// still be the current order (PandaScore's own opponents order isn't
// stable across two fetches of the same match — confirmed in production).
// Swapping actual back onto the poll's own anchor here means every
// vote/option comparison in Settle is correct regardless of what happened
// to the shared match record since this poll was created. A poll saved
// before this anchor existed (FirstTeamID/SecondTeamID both the zero
// value) has nothing to check against, so it scores exactly as before.
func realignToPollTeamOrder(actual competition.MatchScore, match competition.Match, poll prediction.Poll) competition.MatchScore {
	if poll.FirstTeamID == (common.TeamID{}) || match.FirstTeam == nil || match.SecondTeam == nil {
		return actual
	}
	if poll.FirstTeamID == match.SecondTeam.ID && poll.SecondTeamID == match.FirstTeam.ID {
		return competition.MatchScore{First: actual.Second, Second: actual.First}
	}
	return actual
}
