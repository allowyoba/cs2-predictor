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
	groups, batchErr := s.oddsGroups(ctx, work)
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

func (s *OddsLifecycle) oddsGroups(ctx context.Context, work []prediction.OddsWork) (map[competition.GameCode][]competition.Match, error) {
	seen := make(map[common.MatchID]bool, len(work))
	ids := make([]common.MatchID, 0, len(work))
	for _, item := range work {
		if !seen[item.MatchID] {
			seen[item.MatchID] = true
			ids = append(ids, item.MatchID)
		}
	}
	matches, err := loadMatchBatch(ctx, s.Catalog, ids)
	if err != nil && s.Log != nil {
		s.Log.Warn("odds batch lookup failed, retrying individual matches", "reason", common.OperationalFailure(err))
	}
	groups := map[competition.GameCode][]competition.Match{}
	games := map[common.EventID]competition.GameCode{}
	var failures error
	for _, id := range ids {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		m, loaded := matches[id]
		if !loaded {
			m, err = s.Catalog.FindMatch(ctx, id)
			if err != nil {
				failures = errors.Join(failures, err)
				continue
			}
		}
		if !oddsCandidate(m, s.Clock.Now()) {
			continue
		}
		game, known := games[m.EventID]
		if !known {
			event, err := s.Catalog.FindEvent(ctx, m.EventID)
			if err != nil {
				failures = errors.Join(failures, err)
				continue
			}
			if event == nil {
				continue
			}
			game = event.Game
			games[m.EventID] = game
		}
		groups[game] = append(groups[game], *m)
	}
	for _, matches := range groups {
		sort.SliceStable(matches, func(i, j int) bool { return matches[i].ScheduledAt.Before(*matches[j].ScheduledAt) })
	}
	return groups, failures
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
