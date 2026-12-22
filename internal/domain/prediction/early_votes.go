package prediction

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cs2predictor/internal/platform/common"
)

// TelegramVote may arrive before the sendPoll response is stored.
type TelegramVote struct {
	UserID              common.UserID
	UpdateID            int64
	OptionIDs           []int
	OptionPersistentIDs []string
	Username            *string
	DisplayName         string
	ReceivedAt          time.Time
}

type earlyTelegramVoteRepository interface {
	// BufferEarlyVote returns false when publication won the race.
	BufferEarlyVote(ctx context.Context, telegramPollID string, vote TelegramVote) (bool, error)
	ReplayEarlyVotes(ctx context.Context, telegramPollID string, apply func(context.Context, []TelegramVote) error) error
	PollsWithEarlyVotes(context.Context, *common.PollID) ([]common.PollID, error)
	EarlyVoteAllowed(context.Context, common.MatchID, time.Time) (bool, error)
}

func (s *Service) applyEarlyVotes(ctx context.Context, poll Poll) error {
	repo, ok := s.repo.(earlyTelegramVoteRepository)
	if !ok || poll.TelegramPollID == nil {
		return nil
	}
	return repo.ReplayEarlyVotes(ctx, *poll.TelegramPollID, func(ctx context.Context, votes []TelegramVote) error {
		for _, vote := range votes {
			if poll.Status != PollOpen || !vote.ReceivedAt.Before(poll.ClosesAt) {
				continue
			}
			allowed, err := repo.EarlyVoteAllowed(ctx, poll.MatchID, vote.ReceivedAt)
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			result := "accepted"
			if err := s.applyVote(ctx, poll, vote, &result, true); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) RecoverEarlyVotes(ctx context.Context) error {
	repo, ok := s.repo.(earlyTelegramVoteRepository)
	if !ok {
		return nil
	}
	var failures []error
	var after *common.PollID
	for {
		polls, err := repo.PollsWithEarlyVotes(ctx, after)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if len(polls) == 0 {
			return errors.Join(failures...)
		}
		for _, id := range polls {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			if err := s.withCurrentPoll(ctx, id, s.applyEarlyVotes); err != nil {
				failures = append(failures, fmt.Errorf("poll %s: %w", id.Value, err))
			}
		}
		after = &polls[len(polls)-1]
	}
}
