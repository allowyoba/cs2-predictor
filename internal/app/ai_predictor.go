package app

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sync/errgroup"
	"log/slog"
	"time"

	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// Keep slow responses within the job and the two-minute stale-attempt threshold.
const AIForecastTimeout = 75 * time.Second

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
		s.Log.Warn("AI prediction job failed", "error_type", fmt.Sprintf("%T", err))
	}
}
func (s *AIPredictor) dispatch(ctx context.Context) error {
	prepare := ctx
	var deferAfter time.Time
	if deadline, ok := ctx.Deadline(); ok {
		// Defer queued work to the next tick instead of spending quota on a nearly expired job.
		// Keep a preparation allowance for installations with shorter job timeouts.
		if time.Until(deadline) >= AIForecastTimeout+30*time.Second {
			deferAfter = deadline.Add(-AIForecastTimeout)
		}
		var cancel context.CancelFunc
		prepare, cancel = context.WithDeadline(ctx, deadline.Add(-min(45*time.Second, time.Until(deadline)/2)))
		defer cancel()
	}
	if err := s.Store.Enroll(ctx, s.Clock.Now()); err != nil {
		return err
	}
	candidates, err := s.Store.Candidates(prepare, s.Clock.Now())
	if err != nil {
		return err
	}
	if provider, ok := s.Provider.(interface{ Prepare(context.Context) error }); ok && len(candidates) > 0 {
		checkCtx, cancel := context.WithTimeout(prepare, 10*time.Second)
		err := provider.Prepare(checkCtx)
		cancel()
		if err != nil {
			return err
		}
	}
	if quota, ok := s.Provider.(interface {
		FreeRemaining(context.Context) (int, error)
	}); ok && len(candidates) > 0 {
		check, cancel := context.WithTimeout(prepare, 10*time.Second)
		remaining, err := quota.FreeRemaining(check)
		cancel()
		if err != nil {
			return err
		}
		if remaining <= 0 {
			return nil
		}
		candidates = candidates[:min(len(candidates), remaining)]
	}
	var tasks errgroup.Group
	tasks.SetLimit(3)
	for _, candidate := range candidates {
		tasks.Go(func() error {
			if err := s.predict(ctx, prepare, candidate, deferAfter); err != nil {
				s.Log.Warn("AI forecast unavailable", "error_type", fmt.Sprintf("%T", err))
			}
			return nil
		})
	}
	_ = tasks.Wait()
	return s.Store.Enroll(ctx, s.Clock.Now())
}

// Allow another scheduler tick and a full response before kickoff.
func canDeferForecast(ctx context.Context, deferAfter, kickoff time.Time) bool {
	deadline, ok := ctx.Deadline()
	return ok && !deferAfter.IsZero() && kickoff.After(deadline.Add(3*time.Minute))
}

func (s *AIPredictor) predict(ctx, prepare context.Context, candidate aipredictor.Candidate, deferAfter time.Time) error {
	if prepare.Err() != nil {
		return nil
	}
	match, err := s.Catalog.FindMatch(prepare, candidate.MatchID)
	if err != nil {
		return err
	}
	now := s.Clock.Now()
	if match == nil || match.Status != competition.MatchNotStarted || match.ScheduledAt == nil || !now.Before(*match.ScheduledAt) || !match.ParticipantsKnown() {
		return nil
	}
	if canDeferForecast(ctx, deferAfter, *match.ScheduledAt) {
		var cancel context.CancelFunc
		prepare, cancel = context.WithDeadline(prepare, deferAfter)
		defer cancel()
	}
	if prepare.Err() != nil {
		return nil
	}
	event, err := s.Catalog.FindEvent(prepare, match.EventID)
	if err != nil {
		return err
	}
	if event == nil {
		return nil
	}
	facts, err := s.Store.Context(prepare, *match, now)
	if err != nil {
		return err
	}
	in := aipredictor.Input{
		Profile: aipredictor.Profile, ObservedAt: now, Match: *match, Event: *event,
		Allowed: match.Format.PossibleScores(), Points: forecastPoints(match.Format, candidate.Modes),
		Context: facts, Missing: []string{"confirmed map veto", "confirmed substitutions", "LAN/online status", "player-level form", "historical opponent rankings"},
	}

	if prepare.Err() != nil {
		return nil
	}
	if candidate.FastRetry {
		in.Profile = aipredictor.FastRetryProfile
	}
	return s.requestPrediction(ctx, prepare, in)
}
func (s *AIPredictor) requestPrediction(ctx, prepare context.Context, in aipredictor.Input) error {
	id := in.Match.ID
	now := s.Clock.Now()
	match := in.Match
	in.AttemptedAt = now
	var ok bool
	var err error
	if store, supportsSnapshot := s.Store.(interface {
		BeginAttemptForMatch(context.Context, competition.Match, time.Time) (bool, error)
	}); supportsSnapshot {
		ok, err = store.BeginAttemptForMatch(prepare, match, now)
	} else {
		ok, err = s.Store.BeginAttempt(prepare, id, now)
	}
	if err != nil || !ok {
		return err
	}
	requestCtx, cancel := context.WithDeadline(ctx, match.ScheduledAt.Add(-time.Second))
	defer cancel()
	requestCtx, cancelTimeout := context.WithTimeout(requestCtx, AIForecastTimeout)
	defer cancelTimeout()
	answer, err := s.Provider.Predict(requestCtx, in)
	if err != nil {
		code := forecastFailureCode(requestCtx, err)
		s.finish(ctx, id, now, "FAILED", code)
		return err
	}
	if err := answer.Validate(in); err != nil {
		s.finish(ctx, id, now, "FAILED", "invalid_answer")
		return err
	}
	return s.savePrediction(ctx, in, answer)
}

func forecastFailureCode(requestCtx context.Context, err error) string {
	code := "provider_error"
	switch {
	case errors.Is(err, aipredictor.ErrContentFiltered):
		code = "content_filtered"
	case errors.Is(requestCtx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		code = "timeout"
	case errors.Is(err, aipredictor.ErrOutputLimit):
		code = "output_limit"
	case errors.Is(err, aipredictor.ErrChoiceCount):
		code = "choice_count"
	case errors.Is(err, aipredictor.ErrIncompleteResponse):
		code = "incomplete_response"
	case errors.Is(err, aipredictor.ErrProviderRejected):
		code = "provider_rejected"
	case errors.Is(err, aipredictor.ErrInvalidAnswer):
		code = "invalid_answer"
	}
	return code
}
func (s *AIPredictor) savePrediction(ctx context.Context, in aipredictor.Input, answer aipredictor.Answer) error {
	id, now := in.Match.ID, in.AttemptedAt
	// Keep a completed response when the scheduler stops between prediction and persistence.
	writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	err := s.Store.Save(writeCtx, in, answer, s.Clock.Now())
	cancelWrite()
	if errors.Is(err, aipredictor.ErrStale) {
		s.finish(ctx, id, now, "STALE", "match_changed")
	} else if err != nil {
		s.finish(ctx, id, now, "FAILED", "save_error")
	}
	return err
}

func (s *AIPredictor) finish(ctx context.Context, id common.MatchID, startedAt time.Time, status, code string) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	finishedAt := s.Clock.Now()
	var err error
	if store, ok := s.Store.(interface {
		FinishAttemptForStart(context.Context, common.MatchID, time.Time, string, string, time.Time) error
	}); ok {
		err = store.FinishAttemptForStart(writeCtx, id, startedAt, status, code, finishedAt)
	} else if store, ok := s.Store.(interface {
		FinishAttempt(context.Context, common.MatchID, string, string, time.Time) error
	}); ok {
		err = store.FinishAttempt(writeCtx, id, status, code, finishedAt)
	}
	if err != nil {
		s.Log.Warn("AI attempt state unavailable", "error_type", fmt.Sprintf("%T", err))
	}
}

// A single forecast serves all chats. Repeated subscriptions must not weight a ruleset twice.
func forecastPoints(format competition.SeriesFormat, modes []competition.PointsMode) [][]int {
	unique := map[competition.PointsMode]bool{}
	for _, mode := range modes {
		if mode.Valid() {
			unique[mode] = true
		}
	}
	if len(unique) == 0 {
		unique[competition.PointsCurrent] = true
	}
	scores := format.PossibleScores()
	table := make([][]int, len(scores))
	for i, pick := range scores {
		table[i] = make([]int, len(scores))
		for j, actual := range scores {
			for mode := range unique {
				points, _, _ := scoring.CalculateWithMode(pick, actual, format, mode)
				table[i][j] += points
			}
		}
	}
	return table
}
