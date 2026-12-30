package app

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"sort"
	"time"
)

func (s *OddsLifecycle) refreshBatches(ctx context.Context, work []prediction.OddsWork, now time.Time, provider prediction.OddsBatchProvider) error {
	groups := map[competition.GameCode][]competition.Match{}
	var batchErr error
	for _, w := range work {
		m, game, err := s.batchCandidate(ctx, w)
		if err != nil {
			batchErr = errors.Join(batchErr, err)
			continue
		}
		if m != nil {
			groups[game] = append(groups[game], *m)
		}
	}
	order := make([]competition.GameCode, 0, len(groups))
	for _, game := range competition.Games {
		if len(groups[game]) > 0 {
			order = append(order, game)
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		return groups[order[i]][0].ScheduledAt.Before(*groups[order[j]][0].ScheduledAt)
	})
	for _, game := range order {
		matches := groups[game]
		quotes, reasons, fetchErr := lookupOddsBatch(ctx, provider, matches, game)
		batchErr = errors.Join(batchErr, s.recordOddsBatch(ctx, matches, now, quotes, reasons, fetchErr))
		if !errors.Is(fetchErr, prediction.ErrOddsDeferred) {
			batchErr = errors.Join(batchErr, fetchErr)
		}
	}
	return batchErr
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

func lookupOddsBatch(ctx context.Context, provider prediction.OddsBatchProvider, matches []competition.Match, game competition.GameCode) (map[common.MatchID]*prediction.OddsSnapshot, map[common.MatchID]string, error) {
	if withReasons, ok := provider.(prediction.OddsBatchDiagnostics); ok {
		reasons := make(map[common.MatchID]string)
		quotes, err := withReasons.MatchOddsBatchWithReasons(ctx, matches, game, reasons)
		return quotes, reasons, err
	}
	quotes, err := provider.MatchOddsBatch(ctx, matches, game)
	return quotes, nil, err
}

func (s *OddsLifecycle) recordOddsBatch(ctx context.Context, matches []competition.Match, now time.Time, quotes map[common.MatchID]*prediction.OddsSnapshot, reasons map[common.MatchID]string, fetchErr error) error {
	audit, _ := s.Store.(interface {
		RecordOddsAttempt(context.Context, common.MatchID, int, string, time.Time) error
	})
	for _, m := range matches {
		window := prediction.OddsWindow(*m.ScheduledAt, now)
		if window == 0 {
			continue
		}
		q, done := quotes[m.ID]
		if !q.Matches(m.Format) {
			q = nil
		}
		if audit != nil && (done || fetchErr != nil) {
			reason := oddsAttemptReason(q, done, reasons[m.ID], fetchErr)
			if err := audit.RecordOddsAttempt(ctx, m.ID, window, reason, now); err != nil {
				return err
			}
		}
		if done {
			if err := s.Store.RecordOddsSearch(ctx, m, window, q, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func oddsAttemptReason(quote *prediction.OddsSnapshot, done bool, reason string, err error) string {
	switch {
	case quote != nil:
		return "quote_found"
	case reason != "":
		return reason
	case done:
		return "market_unavailable"
	case errors.Is(err, prediction.ErrOddsQuota):
		return "quota_exhausted"
	case errors.Is(err, prediction.ErrOddsDeferred):
		return "provider_deferred"
	default:
		return "provider_error"
	}
}
