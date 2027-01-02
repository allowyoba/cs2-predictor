package prediction

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// Only the fields needed to identify the draft and restore the published terms.
type Publication struct {
	ChatID        common.ChatID
	MatchID       common.MatchID
	First, Second common.TeamID
	Format        competition.SeriesFormat
	ClosesAt      time.Time
	Points        competition.PointsMode
	Mode          OddsMode
	Odds          *OddsSnapshot
	TopicID       *int64
	Options       []Option
}

type receiptStore interface {
	PendingPublications(context.Context) ([]common.PollID, error)
	WithPendingPublication(context.Context, common.PollID, func(context.Context, Poll) error) error
	RestorePublication(context.Context, Poll) (*Poll, error)
}

func (s *Service) RecoverPublications(ctx context.Context) (int, error) {
	repo, ok := s.repo.(receiptStore)
	if !ok {
		return 0, nil
	}
	ids, err := repo.PendingPublications(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	var failures error
	for _, id := range ids {
		if ctx.Err() != nil {
			return count, ctx.Err()
		}
		restored := false
		err := repo.WithPendingPublication(ctx, id, func(ctx context.Context, p Poll) error {
			if p.Status != PollOpen || p.TelegramPollID != nil || p.TelegramMessageID != nil {
				return nil
			}
			saved, err := repo.RestorePublication(ctx, p)
			if err != nil || saved == nil {
				return err
			}
			if saved.TelegramPollID == nil || saved.ID != id {
				return errors.New("invalid recovered poll")
			}
			restored = true
			s.replayAfterPublication(ctx, *saved)
			return nil
		})
		if err != nil {
			failures = errors.Join(failures, err)
		} else if restored {
			count++
		}
	}
	return count, failures
}
