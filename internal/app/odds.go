package app

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"log/slog"
)

type OddsPreparation struct {
	Clock    common.Clock
	Metrics  *Metrics
	Settings prediction.OddsSettings
	Catalog  competition.Catalog
	Provider prediction.OddsProvider
	Local    *InternalOdds
	Log      *slog.Logger
}

func (s *OddsPreparation) PrepareOdds(ctx context.Context, match competition.Match, chat common.ChatID) (*prediction.OddsSnapshot, error) {
	result := "error"
	defer func() {
		if s.Metrics != nil {
			s.Metrics.OddsPreparation.WithLabelValues(result).Inc()
		}
	}()
	enabled, err := s.Settings.FreezeOddsMode(ctx, chat, match.EventID)
	if err != nil || !enabled || s.Provider == nil {
		if err == nil {
			result = "disabled"
			if enabled {
				result = "unconfigured"
			}
		}
		return nil, err
	}
	event, err := s.Catalog.FindEvent(ctx, match.EventID)
	if err != nil {
		return nil, err
	}
	if event == nil {
		result = "event_missing"
		return nil, nil
	}
	odds, err := s.Provider.MatchOdds(ctx, match, event.Game)
	if err != nil {
		result = "provider_error"
		s.Log.Warn("odds unavailable; poll uses standard scoring only", "matchId", match.ID.Value, "error", err)
		return nil, nil
	}
	if !odds.Complete(match.Format.PossibleScores()) {
		result = "incomplete"
		return nil, nil
	}
	result = "ready"
	return odds, nil
}
