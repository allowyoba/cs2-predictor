package app

import (
	"context"
	"math"
	"sync"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type oddsHistory interface {
	OddsModelHistory(context.Context, competition.GameCode, time.Time, time.Time, bool) ([]oddsmodel.Match, error)
	InternalOddsSnapshot(context.Context, common.PollID) (*oddsmodel.Snapshot, error)
	SaveInternalOddsSnapshot(context.Context, common.PollID, oddsmodel.Snapshot) (*oddsmodel.Snapshot, error)
}

// InternalOdds shares one immutable rating per game and training hour.
type InternalOdds struct {
	history oddsHistory
	clock   common.Clock
	mu      sync.Mutex
	models  map[competition.GameCode]trainedOdds
}

type trainedOdds struct {
	rating oddsmodel.Ratings
	cutoff time.Time
}

const InternalOddsSource = prediction.InternalOddsSourcePrefix + oddsmodel.Version

func NewInternalOdds(history oddsHistory, clock common.Clock) *InternalOdds {
	return &InternalOdds{history: history, clock: clock, models: make(map[competition.GameCode]trainedOdds)}
}

func (s *InternalOdds) MatchOddsBatchWithReasons(ctx context.Context, matches []competition.Match, game competition.GameCode, reasons map[common.MatchID]string) (map[common.MatchID]*prediction.OddsSnapshot, error) {
	quotes := make(map[common.MatchID]*prediction.OddsSnapshot, len(matches))
	now := s.clock.Now()
	model, err := s.ratings(ctx, game, now)
	if err != nil {
		return quotes, err
	}
	for _, match := range matches {
		distribution := model.estimate(match, now)
		quote := modelQuote(match, now, model.cutoff, distribution)
		quotes[match.ID] = quote
		if quote == nil && reasons != nil {
			reasons[match.ID] = "model_unavailable"
		}
	}
	return quotes, nil
}

func (s *InternalOdds) MatchOddsBatch(ctx context.Context, matches []competition.Match, game competition.GameCode) (map[common.MatchID]*prediction.OddsSnapshot, error) {
	return s.MatchOddsBatchWithReasons(ctx, matches, game, nil)
}

func (s *InternalOdds) MatchOdds(ctx context.Context, match competition.Match, game competition.GameCode) (*prediction.OddsSnapshot, error) {
	quotes, err := s.MatchOddsBatch(ctx, []competition.Match{match}, game)
	return quotes[match.ID], err
}

func modelQuote(match competition.Match, now, cutoff time.Time, distribution map[competition.MatchScore]float64) *prediction.OddsSnapshot {
	if len(distribution) == 0 {
		return nil
	}
	quote := &prediction.OddsSnapshot{
		FixtureID: match.ID.Value.String(), Bookmaker: InternalOddsSource, ObservedAt: now, TrainedBefore: &cutoff,
		FormatKind: match.Format.Kind, FormatSize: match.Format.Size, Prices: make(map[string]int, len(distribution)),
		Probabilities: make(map[string]float64, len(distribution)),
	}
	for score, probability := range distribution {
		quote.Probabilities[score.String()] = probability
		price := math.Round(100 / probability)
		quote.Prices[score.String()] = int(max(101, min(10000000, price)))
	}
	if !quote.Matches(match.Format) {
		return nil
	}
	return quote
}

func (m trainedOdds) estimate(match competition.Match, now time.Time) map[competition.MatchScore]float64 {
	if match.Status != competition.MatchNotStarted || !match.ParticipantsKnown() || match.ScheduledAt == nil || !match.ScheduledAt.After(now) ||
		(match.ActualStartedAt != nil && !match.ActualStartedAt.After(now)) {
		return nil
	}
	return m.rating.Estimate(match.FirstTeam.ID, match.SecondTeam.ID, match.Format, oddsmodel.MinTeamMaps)
}

func (s *InternalOdds) EstimateForPoll(ctx context.Context, poll common.PollID, match competition.Match, game competition.GameCode) (*oddsmodel.Snapshot, error) {
	snapshot, err := s.history.InternalOddsSnapshot(ctx, poll)
	if err != nil || snapshot != nil {
		return snapshot, err
	}
	now := s.clock.Now()
	model, err := s.ratings(ctx, game, now)
	if err != nil {
		return nil, err
	}
	distribution := model.estimate(match, now)
	if len(distribution) == 0 {
		return nil, nil
	}
	probabilities := make(map[string]float64, len(distribution))
	for score, p := range distribution {
		probabilities[score.String()] = p
	}
	return s.history.SaveInternalOddsSnapshot(ctx, poll, oddsmodel.Snapshot{
		Version: oddsmodel.Version, TrainedBefore: model.cutoff, Probabilities: probabilities,
	})
}

func (s *InternalOdds) ratings(ctx context.Context, game competition.GameCode, now time.Time) (trainedOdds, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := oddsmodel.TrainingCutoff(now)
	model := s.models[game]
	if !model.cutoff.Equal(cutoff) {
		history, err := s.history.OddsModelHistory(ctx, game, oddsmodel.TrainingStart(cutoff), cutoff, false)
		if err != nil {
			return trainedOdds{}, err
		}
		model = trainedOdds{rating: oddsmodel.Train(history, cutoff), cutoff: cutoff}
		s.models[game] = model
	}
	return model, nil
}
