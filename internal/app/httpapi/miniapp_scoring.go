package httpapi

import (
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
)

type pollScoringDTO struct {
	Mode   competition.PointsMode `json:"mode"`
	Series string                 `json:"series"`
	Awards []int                  `json:"awards"`
}

// Use the poll's published mode and the same awards as settlement. Distance
// scoring depends on both team scores, so only its maximum is shown.
func pollScoring(mode competition.PointsMode, format competition.SeriesFormat) *pollScoringDTO {
	if !mode.Valid() || format.Size <= 0 {
		return nil
	}
	switch format.Kind {
	case competition.BestOf, competition.FirstTo, competition.FixedMaps:
	default:
		return nil
	}
	exact := mode.ExactAward(format)
	rule := &pollScoringDTO{Mode: mode, Series: format.Label(), Awards: []int{exact}}
	if mode == competition.PointsDistance {
		return rule
	}
	if mode != competition.PointsExact {
		scores := format.PossibleScores()
		for _, pick := range scores {
			if pick.Outcome() != competition.OutcomeFirst {
				break
			}
			points, _, _ := scoring.CalculateWithMode(pick, scores[0], format, mode)
			if points > 0 && points != rule.Awards[len(rule.Awards)-1] {
				rule.Awards = append(rule.Awards, points)
			}
		}
	}
	rule.Awards = append(rule.Awards, 0)
	return rule
}
