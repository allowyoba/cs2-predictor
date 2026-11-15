package app

import (
	"context"
	"sync"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/oddsmodel"
	"cs2predictor/internal/platform/common"
)

type oddsHistory interface {
	OddsModelHistory(context.Context, time.Time, time.Time, bool) ([]oddsmodel.Match, error)
	InternalOddsSnapshot(context.Context, common.PollID) (*oddsmodel.Snapshot, error)
	SaveInternalOddsSnapshot(context.Context, common.PollID, oddsmodel.Snapshot) (*oddsmodel.Snapshot, error)
}

// InternalOdds shares one immutable ratings snapshot across chats.
type InternalOdds struct {
	history   oddsHistory
	clock     common.Clock
	mu        sync.Mutex
	rating    oddsmodel.Ratings
	trainedAt time.Time
}

func NewInternalOdds(history oddsHistory, clock common.Clock) *InternalOdds {
	return &InternalOdds{history: history, clock: clock}
}

func (s *InternalOdds) EstimateForPoll(ctx context.Context, poll common.PollID, match competition.Match) (*oddsmodel.Snapshot, error) {
	snapshot, err := s.history.InternalOddsSnapshot(ctx, poll)
	if err != nil || snapshot != nil {
		return snapshot, err
	}
	now := s.clock.Now()
	if !match.ParticipantsKnown() || match.ScheduledAt == nil || !match.ScheduledAt.After(now) {
		return nil, nil
	}
	rating, cutoff, err := s.ratings(ctx, now)
	if err != nil {
		return nil, err
	}
	distribution := rating.Estimate(match.FirstTeam.ID, match.SecondTeam.ID, match.Format, 10)
	if len(distribution) == 0 {
		return nil, nil
	}
	probabilities := make(map[string]float64, len(distribution))
	for score, p := range distribution {
		probabilities[score.String()] = p
	}
	return s.history.SaveInternalOddsSnapshot(ctx, poll, oddsmodel.Snapshot{
		Version: oddsmodel.Version, TrainedBefore: cutoff, Probabilities: probabilities,
	})
}

func (s *InternalOdds) ratings(ctx context.Context, now time.Time) (oddsmodel.Ratings, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trainedAt.IsZero() || now.Sub(s.trainedAt) >= time.Hour {
		history, err := s.history.OddsModelHistory(ctx, oddsmodel.TrainingStart(now), now, false)
		if err != nil {
			return oddsmodel.Ratings{}, time.Time{}, err
		}
		s.rating = oddsmodel.Train(history, now)
		s.trainedAt = now
	}
	return s.rating, s.trainedAt, nil
}
