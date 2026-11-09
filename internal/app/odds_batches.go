package app

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"errors"
	"time"
)

func (s *OddsLifecycle) refreshBatches(ctx context.Context, work []prediction.OddsWork, now time.Time, provider prediction.OddsBatchProvider) error {
	groups := map[competition.GameCode][]competition.Match{}
	for _, w := range work {
		m, game, err := s.batchCandidate(ctx, w)
		if err != nil {
			return err
		}
		if m != nil {
			groups[game] = append(groups[game], *m)
		}
	}
	for _, game := range competition.Games {
		matches := groups[game]
		if len(matches) == 0 {
			continue
		}
		quotes, fetchErr := provider.MatchOddsBatch(ctx, matches, game)
		for _, m := range matches {
			q, done := quotes[m.ID]
			if !done {
				continue
			}
			if !q.Matches(m.Format) {
				q = nil
			}
			window := prediction.OddsWindow(*m.ScheduledAt, now)
			if window == 0 {
				continue
			}
			if err := s.Store.RecordOddsSearch(ctx, m, window, q, now); err != nil {
				return err
			}
		}
		if errors.Is(fetchErr, prediction.ErrOddsDeferred) {
			return nil
		}
		if fetchErr != nil {
			return fetchErr
		}
	}
	return nil
}
func (s *OddsLifecycle) batchCandidate(ctx context.Context, w prediction.OddsWork) (*competition.Match, competition.GameCode, error) {
	m, err := s.Catalog.FindMatch(ctx, w.MatchID)
	if err != nil {
		return nil, "", err
	}
	if m == nil || !m.ParticipantsKnown() || m.ScheduledAt == nil || m.Status != competition.MatchNotStarted {
		return nil, "", nil
	}
	if prediction.OddsWindow(*m.ScheduledAt, s.Clock.Now()) == 0 {
		return nil, "", nil
	}
	e, err := s.Catalog.FindEvent(ctx, m.EventID)
	if err != nil {
		return nil, "", err
	}
	if e == nil {
		return nil, "", nil
	}
	return m, e.Game, nil
}
