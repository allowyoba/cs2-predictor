package app

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

type OddsLifecycleStore interface {
	prediction.OddsPolicyStore
	QuoteForMatch(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
	QuoteForLock(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
	OddsWork(context.Context, time.Time) ([]prediction.OddsWork, error)
	RecordOddsSearch(context.Context, competition.Match, int, *prediction.OddsSnapshot, time.Time) error
	PendingOddsPolls(context.Context, time.Time) ([]prediction.Poll, error)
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
	if policy.Mode == prediction.OddsInstant {
		plan.Final = true
		return plan, nil
	}
	now := s.currentTime()
	if !oddsQuoteRequired(policy.Mode, m, now) {
		return plan, nil
	}
	store, ok := s.Settings.(interface {
		QuoteForMatch(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
	})
	if !ok {
		return plan, nil
	}
	var q *prediction.OddsSnapshot
	if policy.Mode == prediction.OddsLate {
		if locked, ok := s.Settings.(interface {
			QuoteForLock(context.Context, competition.Match) (*prediction.OddsSnapshot, error)
		}); ok {
			q, err = locked.QuoteForLock(ctx, m)
		}
	} else {
		q, err = store.QuoteForMatch(ctx, m)
	}
	if err != nil {
		return plan, err
	}
	if !q.Matches(m.Format) {
		q = s.localQuote(ctx, m, now)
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
	BotID    int64
	Store    OddsLifecycleStore
	Catalog  competition.Catalog
	Provider prediction.OddsProvider
	Lock     common.ClusterLock
	Clock    common.Clock
	Log      *slog.Logger
}

// RefreshPreviews never advances a poll's scoring policy.
func (s *OddsLifecycle) RefreshPreviews(ctx context.Context) {
	_, err := s.Lock.Execute(ctx, "cs2predictor:market-previews", func(ctx context.Context) error {
		now := s.Clock.Now()
		refreshErr := s.refresh(ctx, now)
		if store, ok := s.Store.(interface {
			QueueMarketPreviews(context.Context, time.Time) error
		}); ok {
			return errors.Join(refreshErr, store.QueueMarketPreviews(ctx, s.Clock.Now()))
		}
		return refreshErr
	})
	if err != nil {
		s.Log.Warn("market preview unavailable", "reason", common.OperationalFailure(err))
	}
}

func (s *OddsLifecycle) Dispatch(ctx context.Context) {
	_, err := s.Lock.Execute(ctx, "cs2predictor:odds-lifecycle", func(ctx context.Context) error { return s.dispatch(ctx) })
	if err != nil {
		s.Log.Warn("odds lifecycle failed", "reason", common.OperationalFailure(err))
	}
}
func (s *OddsLifecycle) dispatch(ctx context.Context) error {
	now := s.Clock.Now()
	var replayErr error
	if inbox, ok := s.Store.(interface {
		RecoverOddsVotes(context.Context, int64) error
	}); ok && s.BotID > 0 {
		replayErr = inbox.RecoverOddsVotes(ctx, s.BotID)
	}
	refreshErr := errors.Join(replayErr, s.refresh(ctx, now))
	polls, err := s.Store.PendingOddsPolls(ctx, now)
	if err != nil {
		return errors.Join(refreshErr, err)
	}
	var advanceErr error
	for _, p := range polls {
		advanceErr = errors.Join(advanceErr, s.advance(ctx, p, now))
	}
	return errors.Join(refreshErr, advanceErr)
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
	var refreshErr error
	for _, w := range work {
		err := s.refreshOne(ctx, w, now)
		if errors.Is(err, prediction.ErrOddsDeferred) {
			break
		}
		refreshErr = errors.Join(refreshErr, err)
	}
	return refreshErr
}
func oddsCandidate(m *competition.Match, now time.Time) bool {
	return m != nil && m.ParticipantsKnown() && m.ScheduledAt != nil && m.Status == competition.MatchNotStarted &&
		m.ActualStartedAt == nil && m.ScheduledAt.After(now) && prediction.OddsWindow(*m.ScheduledAt, now) != 0
}

func (s *OddsLifecycle) refreshOne(ctx context.Context, w prediction.OddsWork, now time.Time) error {
	m, err := s.Catalog.FindMatch(ctx, w.MatchID)
	if err != nil {
		return err
	}
	if !oddsCandidate(m, now) {
		return nil
	}
	window := prediction.OddsWindow(*m.ScheduledAt, now)
	event, err := s.Catalog.FindEvent(ctx, m.EventID)
	if err != nil {
		return err
	}
	if event == nil {
		return nil
	}
	q, fetchErr := s.Provider.MatchOdds(ctx, *m, event.Game)
	if fetchErr != nil {
		return fmt.Errorf("refresh odds for match %s: %w", m.ID.Value, fetchErr)
	}
	if !q.Matches(m.Format) {
		q = nil
	}
	return s.Store.RecordOddsSearch(ctx, *m, window, q, now)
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

func (s *OddsPreparation) localQuote(ctx context.Context, m competition.Match, now time.Time) *prediction.OddsSnapshot {
	if s.Local == nil || s.Catalog == nil || m.ScheduledAt == nil || m.ScheduledAt.Sub(now) <= time.Minute || prediction.OddsWindow(*m.ScheduledAt, now) == 0 {
		return nil
	}
	event, err := s.Catalog.FindEvent(ctx, m.EventID)
	if err != nil || event == nil {
		return nil
	}
	q, err := s.Local.MatchOdds(ctx, m, event.Game)
	if err != nil {
		return nil
	}
	return q
}

// Called inside the poll publication transaction. Failed sends roll back the estimate.
func (s *OddsPreparation) PrepareInstant(ctx context.Context, p prediction.Poll) (*prediction.OddsSnapshot, error) {
	store, ok := s.Settings.(interface {
		FreezeInstant(context.Context, prediction.Poll) error
	})
	if !ok || s.Catalog == nil || s.Local == nil {
		return nil, nil
	}
	m, err := s.Catalog.FindMatch(ctx, p.MatchID)
	if err != nil {
		return nil, err
	}
	now := s.Clock.Now()
	if !prediction.OddsPollMatches(p, m, now) {
		return nil, errors.New("instant poll fixture changed")
	}
	event, err := s.Catalog.FindEvent(ctx, m.EventID)
	if err != nil || event == nil {
		return nil, err
	}
	q, err := s.Local.MatchOdds(ctx, *m, event.Game)
	if err != nil || !q.IsInternal() || !q.Matches(m.Format) {
		return nil, nil
	}
	p.Odds = q
	return q, store.FreezeInstant(ctx, p)
}

func (s *OddsPreparation) currentTime() time.Time {
	if s.Clock != nil {
		return s.Clock.Now()
	}
	return time.Now()
}
