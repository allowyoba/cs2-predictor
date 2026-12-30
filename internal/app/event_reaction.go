package app

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"time"
)

type EventReactions interface {
	QueueEventReaction(context.Context, common.EventID, bool) error
	ClaimEventReaction(context.Context) (common.EventID, bool, int64, error)
	FinishEventReaction(context.Context, common.EventID, int64, bool) error
}

func (s *CompetitionSynchronization) ProcessEventReactions(ctx context.Context) {
	s.guarded(ctx, "event-reactions", func(ctx context.Context) error {
		var failures error
		for range 64 {
			id, closing, rev, err := s.Reactions.ClaimEventReaction(ctx)
			if err != nil || rev == 0 {
				return errors.Join(failures, err)
			}
			work, cancel := context.WithTimeout(ctx, 90*time.Second)
			err = s.reactToEvent(work, id, closing)
			cancel()
			if err != nil {
				failures = errors.New("event reaction failed")
			}
			if ack := s.Reactions.FinishEventReaction(ctx, id, rev, err == nil); ack != nil {
				return errors.Join(failures, ack)
			}
		}
		return failures
	})
}

func (s *CompetitionSynchronization) reactToEvent(ctx context.Context, id common.EventID, closing bool) error {
	event, err := s.Catalog.FindEvent(ctx, id)
	if err != nil || event == nil {
		return err
	}
	if closing {
		if event.Status == competition.EventFinished {
			return s.EventCompletion.Complete(ctx, *event)
		}
		return nil
	}
	if event.Tier.IsTopTier() && event.IsSubscribable(s.Clock.Now()) {
		return s.announceBigEvent(ctx, *event)
	}
	return nil
}
