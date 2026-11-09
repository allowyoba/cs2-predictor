package app

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
	"errors"
	"log/slog"
	"time"
)

type OddsLifecycleStore interface {
	prediction.OddsPolicyStore
	QuoteForMatch(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
	QuoteForLock(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
	OddsWork(context.Context, time.Time) ([]prediction.OddsWork, error)
	RecordOddsSearch(context.Context, competition.Match, int, *prediction.OddsSnapshot, time.Time) error
	PendingOddsPolls(context.Context) ([]prediction.Poll, error)
	FinishOddsPoll(context.Context, prediction.Poll, competition.Match, *prediction.OddsSnapshot, time.Time) error
}

func (s *OddsPreparation) PreparePolicy(ctx context.Context, m competition.Match, id common.ChatID) (prediction.OddsPlan, error) {
	plan, err := s.preparePolicy(ctx, m, id)
	if s.Metrics != nil {
		s.Metrics.OddsPreparation.WithLabelValues(oddsPlanResult(plan, err)).Inc()
	}
	return plan, err
}
func oddsPlanResult(plan prediction.OddsPlan, err error) string {
	if err != nil {
		return "error"
	}
	if plan.Mode == "" {
		return "disabled"
	}
	if plan.Defer {
		return "waiting"
	}
	if plan.Snapshot != nil {
		return "ready"
	}
	if plan.Final {
		return "incomplete"
	}
	return "pending"
}
func (s *OddsPreparation) preparePolicy(ctx context.Context, m competition.Match, id common.ChatID) (prediction.OddsPlan, error) {
	policies, ok := s.Settings.(prediction.OddsPolicyStore)
	if !ok {
		q, err := s.PrepareOdds(ctx, m, id)
		return prediction.OddsPlan{Snapshot: q}, err
	}
	enabled, err := s.Settings.FreezeOddsMode(ctx, id, m.EventID)
	if err != nil || !enabled {
		return prediction.OddsPlan{}, err
	}
	policy, err := policies.OddsPolicy(ctx, id)
	if err != nil {
		return prediction.OddsPlan{}, err
	}
	plan := prediction.OddsPlan{Mode: policy.Mode}
	now := time.Now()
	if s.Clock != nil {
		now = s.Clock.Now()
	}
	if !oddsQuoteRequired(policy.Mode, m, now) {
		return plan, nil
	}
	store, ok := s.Settings.(interface {
		QuoteForMatch(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
	})
	if !ok {
		return plan, nil
	}
	q, err := store.QuoteForMatch(ctx, m)
	if policy.Mode == prediction.OddsLate {
		if locked, ok := s.Settings.(interface {
			QuoteForLock(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
		}); ok {
			q, err = locked.QuoteForLock(ctx, m)
		}
	}
	if err != nil {
		return plan, err
	}
	if q.Matches(m.Format) {
		plan.Snapshot = q
		plan.Final = true
		return plan, nil
	}
	plan.Defer = policy.Mode == prediction.OddsWait && m.ScheduledAt != nil && m.ScheduledAt.Sub(now) > 3*time.Hour
	plan.Final = !plan.Defer
	return plan, nil
}

type OddsLifecycle struct {
	Predictions interface {
		Ensure(context.Context, competition.Match, common.ChatID, *int64) (prediction.Poll, bool, error)
	}
	Store    OddsLifecycleStore
	Catalog  competition.Catalog
	Provider prediction.OddsProvider
	Lock     common.ClusterLock
	Clock    common.Clock
	Log      *slog.Logger
}

func (s *OddsLifecycle) Dispatch(ctx context.Context) {
	_, err := s.Lock.Execute(ctx, "cs2predictor:odds-lifecycle", func(ctx context.Context) error { return s.dispatch(ctx) })
	if err != nil {
		s.Log.Warn("odds lifecycle failed", "error", err)
	}
}
func (s *OddsLifecycle) dispatch(ctx context.Context) error {
	now := s.Clock.Now()
	if err := s.refresh(ctx, now); err != nil {
		return err
	}
	if err := s.publishWaiting(ctx, now); err != nil {
		return err
	}
	polls, err := s.Store.PendingOddsPolls(ctx)
	if err != nil {
		return err
	}
	for _, p := range polls {
		if err := s.advance(ctx, p, now); err != nil {
			return err
		}
	}
	return nil
}
func (s *OddsLifecycle) refresh(ctx context.Context, now time.Time) error {
	if s.Provider == nil {
		return nil
	}
	work, err := s.Store.OddsWork(ctx, now)
	if err != nil {
		return err
	}
	if batch, ok := s.Provider.(prediction.OddsBatchProvider); ok {
		return s.refreshBatches(ctx, work, now, batch)
	}
	for _, w := range work {
		if err := s.refreshOne(ctx, w, now); err != nil {
			if errors.Is(err, prediction.ErrOddsDeferred) {
				return nil
			}
			return err
		}
	}
	return nil
}
func (s *OddsLifecycle) refreshOne(ctx context.Context, w prediction.OddsWork, now time.Time) error {
	m, err := s.Catalog.FindMatch(ctx, w.MatchID)
	if err != nil {
		return err
	}
	if m == nil || !m.ParticipantsKnown() || m.ScheduledAt == nil || m.Status != competition.MatchNotStarted {
		return nil
	}
	window := prediction.OddsWindow(*m.ScheduledAt, now)
	if window == 0 {
		return nil
	}
	event, err := s.Catalog.FindEvent(ctx, m.EventID)
	if err != nil {
		return err
	}
	if event == nil {
		return nil
	}
	q, fetchErr := s.Provider.MatchOdds(ctx, *m, event.Game)
	if errors.Is(fetchErr, prediction.ErrOddsDeferred) {
		return fetchErr
	}
	if fetchErr != nil {
		s.Log.Warn("odds refresh unavailable", "matchId", m.ID.Value, "error", fetchErr)
	}
	if !q.Matches(m.Format) {
		q = nil
	}
	return s.Store.RecordOddsSearch(ctx, *m, window, q, now)
}
func (s *OddsLifecycle) publishWaiting(ctx context.Context, now time.Time) error {
	if s.Predictions == nil {
		return nil
	}
	store, ok := s.Store.(interface {
		OddsPublications(context.Context, time.Time) ([]prediction.OddsPublication, error)
	})
	if !ok {
		return nil
	}
	publications, err := store.OddsPublications(ctx, now)
	if err != nil {
		return err
	}
	ctx = withPublicationReads(ctx)
	for _, destination := range publications {
		m, err := s.Catalog.FindMatch(ctx, destination.MatchID)
		if err != nil {
			return err
		}
		if m == nil || !m.ParticipantsKnown() {
			continue
		}
		if _, _, err := s.Predictions.Ensure(ctx, *m, destination.ChatID, destination.TopicID); err != nil {
			s.Log.Warn("odds poll publication deferred", "error", err)
		}
	}
	return nil
}
func (s *OddsLifecycle) advance(ctx context.Context, p prediction.Poll, now time.Time) error {
	m, err := s.Catalog.FindMatch(ctx, p.MatchID)
	if err != nil {
		return err
	}
	if !prediction.OddsPollMatches(p, m, now) {
		return nil
	}
	if p.OddsMode == prediction.OddsLate && now.Before(p.ClosesAt.Add(-time.Hour)) {
		return nil
	}
	var q *prediction.OddsSnapshot
	if p.OddsMode == prediction.OddsLate {
		q, err = s.Store.QuoteForLock(ctx, *m)
	} else {
		q, err = s.Store.QuoteForMatch(ctx, *m)
	}
	if err != nil {
		return err
	}
	if !q.Matches(m.Format) {
		q = nil
	}
	if q == nil && now.Before(p.ClosesAt.Add(-time.Hour)) {
		return nil
	}
	return s.Store.FinishOddsPoll(ctx, p, *m, q, now)
}

func oddsQuoteRequired(mode prediction.OddsMode, m competition.Match, now time.Time) bool {
	if mode == prediction.OddsWait {
		return true
	}
	return mode == prediction.OddsLate && m.ScheduledAt != nil && !now.Before(m.ScheduledAt.Add(-time.Hour))
}
