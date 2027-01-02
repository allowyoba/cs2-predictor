package prediction

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cybersport-predictor/internal/platform/common"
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
	WithPendingPoll(context.Context, common.PollID, func(context.Context, Poll) error) error
	PollsWithEarlyVotes(context.Context, *common.PollID) ([]common.PollID, error)
	EarlyVoteAllowed(context.Context, common.MatchID, time.Time) (bool, error)
}

// Replay has its own savepoint. Keep the binding if the vote needs a later sweep.
func (s *Service) replayAfterPublication(ctx context.Context, poll Poll) {
	start := time.Now()
	if err := s.applyEarlyVotes(ctx, poll); err != nil {
		s.observe("early_vote_replay", "deferred", start, 0)
	}
}

func (s *Service) applyEarlyVotes(ctx context.Context, poll Poll) error {
	repo, ok := s.repo.(earlyTelegramVoteRepository)
	if !ok || poll.TelegramPollID == nil {
		return nil
	}
	return repo.ReplayEarlyVotes(ctx, *poll.TelegramPollID, func(ctx context.Context, votes []TelegramVote) error {
		for _, vote := range votes {
			start := time.Now()
			result := "accepted"
			if err := s.applyBufferedVote(ctx, repo, poll, vote, &result); err != nil {
				return err
			}
			n := 0
			if result == "accepted" || result == "withdrawn" {
				n = 1
			}
			s.observe("vote", result, start, n)
		}
		return nil
	})
}

func (s *Service) applyBufferedVote(ctx context.Context, repo earlyTelegramVoteRepository, poll Poll, vote TelegramVote, result *string) error {
	if poll.Status == PollClosed {
		return s.applyReceivedVote(ctx, poll, vote, result, true)
	}
	if poll.Status != PollOpen || !vote.ReceivedAt.Before(poll.ClosesAt) {
		*result = "closed"
		return nil
	}
	allowed, err := repo.EarlyVoteAllowed(ctx, poll.MatchID, vote.ReceivedAt)
	if err != nil || !allowed {
		*result = "closed"
		return err
	}
	return s.applyVote(ctx, poll, vote, result, true)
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
			if err := repo.WithPendingPoll(ctx, id, s.applyEarlyVotes); err != nil {
				failures = append(failures, fmt.Errorf("poll %s: %w", id.Value, err))
			}
		}
		after = &polls[len(polls)-1]
	}
}

// ReceiveTelegramVote hands off to the same queue used to bridge publication races.
func (s *Service) ReceiveTelegramVote(ctx context.Context, botID int64, pollID string, vote TelegramVote) error {
	start := time.Now()
	if !vote.validChoice() || vote.UserID.Value <= 0 || pollID == "" {
		s.observe("vote", "invalid_option", start, 0)
		return nil
	}
	inbox, ok := s.repo.(interface {
		EnqueueTelegramVote(context.Context, int64, string, TelegramVote) (bool, error)
		WithTelegramPoll(context.Context, string, func(context.Context, Poll) error) error
	})
	if !ok || botID <= 0 || vote.ReceivedAt.IsZero() {
		return errors.New("vote inbox not configured")
	}
	stored, err := inbox.EnqueueTelegramVote(ctx, botID, pollID, vote)
	if err != nil {
		s.observe("vote", "error", start, 0)
		return err
	}
	if !stored {
		s.observe("vote", "reused", start, 0)
		return nil
	}
	s.observe("vote", "buffered", start, 0)
	// A failed fast path leaves the durable vote for the close sweep.
	fast, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = inbox.WithTelegramPoll(fast, pollID, s.applyEarlyVotes)
	if err != nil {
		s.observe("early_vote_replay", "deferred", start, 0)
	}
	return nil
}
