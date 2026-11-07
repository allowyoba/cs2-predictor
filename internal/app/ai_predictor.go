package app

import (
	"context"
	"log/slog"
	"time"

	"cs2predictor/internal/domain/aipredictor"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

type AIPredictor struct {
	Store    aipredictor.Store
	Catalog  competition.Catalog
	Provider aipredictor.Provider
	Lock     common.ClusterLock
	Clock    common.Clock
	Log      *slog.Logger
}

func (s *AIPredictor) Dispatch(ctx context.Context) {
	_, err := s.Lock.Execute(ctx, "cs2predictor:ai-predictor", s.dispatch)
	if err != nil {
		s.Log.Warn("AI prediction job failed", "error", err)
	}
}
func (s *AIPredictor) dispatch(ctx context.Context) error {
	if err := s.Store.Enroll(ctx, s.Clock.Now()); err != nil {
		return err
	}
	candidates, err := s.Store.Candidates(ctx, s.Clock.Now())
	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		if err := s.predict(ctx, candidate.MatchID); err != nil {
			s.Log.Warn("AI forecast unavailable", "matchId", candidate.MatchID.Value, "error", err)
		}
	}
	return s.Store.Enroll(ctx, s.Clock.Now())
}
func (s *AIPredictor) predict(ctx context.Context, id common.MatchID) error {
	match, err := s.Catalog.FindMatch(ctx, id)
	if err != nil {
		return err
	}
	now := s.Clock.Now()
	if match == nil || match.Status != competition.MatchNotStarted || match.ScheduledAt == nil || !now.Before(*match.ScheduledAt) || !match.ParticipantsKnown() {
		return nil
	}
	event, err := s.Catalog.FindEvent(ctx, match.EventID)
	if err != nil {
		return err
	}
	if event == nil {
		return nil
	}
	facts, err := s.Store.Context(ctx, *match, now)
	if err != nil {
		return err
	}
	in := aipredictor.Input{
		Profile: aipredictor.Profile, ObservedAt: now, Match: *match, Event: *event,
		Allowed: match.Format.PossibleScores(), ExactPoints: match.Format.ExactPoints(), OutcomePoints: 1,
		Context: facts, Missing: []string{"confirmed map veto", "confirmed substitutions", "LAN/online status", "player-level form", "historical opponent rankings"},
	}

	ok, err := s.Store.BeginAttempt(ctx, id, now)
	if err != nil || !ok {
		return err
	}
	requestCtx, cancel := context.WithDeadline(ctx, match.ScheduledAt.Add(-time.Second))
	defer cancel()
	requestCtx, cancelTimeout := context.WithTimeout(requestCtx, 45*time.Second)
	defer cancelTimeout()
	answer, err := s.Provider.Predict(requestCtx, in)
	if err != nil {
		return err
	}
	if err := answer.Validate(in); err != nil {
		return err
	}
	return s.Store.Save(ctx, in, answer, s.Clock.Now())
}
