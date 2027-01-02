package oddsmodel

import (
	"time"

	"cybersport-predictor/internal/domain/competition"
)

func (m Match) hasFreshMarket() bool {
	cutoff := m.StartedAt.Add(-PrematchHorizon)
	return !m.MarketObservedAt.After(cutoff) && !m.MarketObservedAt.Before(m.StartedAt.Add(-time.Hour))
}

// Comparisons and training must use the same complete, pre-cutoff board.
func (m Match) prematchPrices(options []competition.MatchScore) map[string]int {
	if m.MarketObservedAt.IsZero() || m.MarketObservedAt.After(prematchTime(m)) || len(m.MarketPrices) != len(options) || len(options) == 0 {
		return nil
	}
	for _, score := range options {
		if m.MarketPrices[score.String()] <= 100 {
			return nil
		}
	}
	return m.MarketPrices
}

type MarketEvaluation struct {
	ModelBrier    *float64 `json:"model_outcome_brier"`
	MarketBrier   *float64 `json:"market_outcome_brier"`
	Matched       int      `json:"matched"`
	ModelLogLoss  *float64 `json:"model_exact_score_log_loss"`
	MarketLogLoss *float64 `json:"market_exact_score_log_loss"`
}

type marketScores struct {
	matched                 int
	model, market           float64
	modelBrier, marketBrier float64
}

func pairedScores(match Match, options []competition.MatchScore, loss, outcome float64) marketScores {
	prices := match.prematchPrices(options)
	if prices == nil {
		return marketScores{}
	}
	d := make(map[competition.MatchScore]float64, len(options))
	var total float64
	for _, score := range options {
		d[score] = 100 / float64(prices[score.String()])
		total += d[score]
	}
	if d[match.Final] == 0 {
		return marketScores{}
	}
	for _, score := range options {
		d[score] /= total
	}
	marketLoss, marketBrier := forecastLoss(options, d, match.Final)
	return marketScores{matched: 1, model: loss, market: marketLoss, modelBrier: outcome, marketBrier: marketBrier}
}

func (s *marketScores) add(pair marketScores) {
	s.matched += pair.matched
	s.model += pair.model
	s.market += pair.market
	s.modelBrier += pair.modelBrier
	s.marketBrier += pair.marketBrier
}

func (s marketScores) result() MarketEvaluation {
	r := MarketEvaluation{Matched: s.matched}
	if s.matched > 0 {
		n := float64(s.matched)
		model, market := s.model/n, s.market/n
		r.ModelLogLoss, r.MarketLogLoss = &model, &market
		modelBrier, marketBrier := s.modelBrier/n, s.marketBrier/n
		r.ModelBrier, r.MarketBrier = &modelBrier, &marketBrier
	}
	return r
}

type FormatComparison struct {
	Eligible    int              `json:"eligible"`
	Predicted   int              `json:"predicted"`
	Market      MarketEvaluation `json:"market_comparison"`
	FreshMarket MarketEvaluation `json:"fresh_market_comparison"`
}

type comparisonTotals struct {
	eligible, predicted int
	all, fresh          marketScores
}

func (t *comparisonTotals) observe(pair marketScores, fresh bool) {
	t.predicted++
	t.all.add(pair)
	if fresh {
		t.fresh.add(pair)
	}
}
