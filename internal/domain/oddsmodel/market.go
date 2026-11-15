package oddsmodel

import (
	"math"
	"time"

	"cs2predictor/internal/domain/competition"
)

func (m Match) hasFreshMarket() bool {
	cutoff := m.StartedAt.Add(-PrematchHorizon)
	return !m.MarketObservedAt.After(cutoff) && !m.MarketObservedAt.Before(m.StartedAt.Add(-time.Hour))
}

type MarketEvaluation struct {
	Matched       int      `json:"matched"`
	ModelLogLoss  *float64 `json:"model_exact_score_log_loss"`
	MarketLogLoss *float64 `json:"market_exact_score_log_loss"`
}

type marketScores struct {
	matched       int
	model, market float64
}

func (s *marketScores) add(match Match, distribution map[competition.MatchScore]float64, observed float64) {
	if len(match.MarketPrices) != len(distribution) {
		return
	}
	var total, implied float64
	for score := range distribution {
		price := match.MarketPrices[score.String()]
		if price <= 100 {
			return
		}
		p := 100 / float64(price)
		total += p
		if score == match.Final {
			implied = p
		}
	}
	if implied <= 0 {
		return
	}
	s.matched++
	s.model -= math.Log(observed)
	s.market -= math.Log(implied / total)
}

func (s marketScores) result() MarketEvaluation {
	r := MarketEvaluation{Matched: s.matched}
	if s.matched > 0 {
		n := float64(s.matched)
		model, market := s.model/n, s.market/n
		r.ModelLogLoss, r.MarketLogLoss = &model, &market
	}
	return r
}
