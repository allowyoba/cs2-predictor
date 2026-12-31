package oddspapi

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
)

type historicalSelection struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	Price     float64   `json:"price"`
	Active    bool      `json:"active"`
}

type historicalResponse struct {
	FixtureID  string `json:"fixtureId"`
	Bookmakers map[string]struct {
		Markets map[string]struct {
			Outcomes map[string]struct {
				Players map[string][]historicalSelection `json:"players"`
			} `json:"outcomes"`
		} `json:"markets"`
	} `json:"bookmakers"`
}

// HistoricalScoreQuote reconstructs the complete active market at a cutoff.
func HistoricalScoreQuote(game competition.GameCode, raw []byte, fixtureID, book string, format competition.SeriesFormat, cutoff time.Time) (*prediction.OddsSnapshot, error) {
	sport := oddsSport(game)
	if sport == 0 {
		return nil, fmt.Errorf("unsupported archive discipline")
	}
	var response historicalResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("decode historical odds: %w", err)
	}
	if fixtureID == "" || response.FixtureID != fixtureID {
		return nil, fmt.Errorf("historical odds fixture mismatch")
	}
	marketID, mapping := scoreMarket(sport, format)
	outcomes := response.Bookmakers[book].Markets[marketID].Outcomes
	result := &prediction.OddsSnapshot{
		FixtureID: fixtureID, Bookmaker: book, FormatKind: format.Kind, FormatSize: format.Size,
		Prices: make(map[string]int),
	}
	possible := format.PossibleScores()
	if len(possible) == 0 {
		return nil, nil
	}
	for id, score := range mapping {
		if !slices.Contains(possible, score) {
			continue
		}
		current := historicalAt(outcomes[id].Players["0"], cutoff)
		if !validPrice(selection{Active: current.Active, Price: current.Price}) {
			return nil, nil
		}
		result.Prices[score.String()] = int(math.Round(current.Price * 100))
		// The board is only as fresh as its oldest essential outcome.
		if result.ObservedAt.IsZero() || current.CreatedAt.Before(result.ObservedAt) {
			result.ObservedAt = current.CreatedAt
		}
	}
	if !result.Complete(possible) {
		return nil, nil
	}
	return result, nil
}

func historicalAt(history []historicalSelection, cutoff time.Time) historicalSelection {
	var best historicalSelection
	for _, item := range history {
		if item.CreatedAt.IsZero() || item.CreatedAt.After(cutoff) {
			continue
		}
		if item.CreatedAt.After(best.CreatedAt) || item.CreatedAt.Equal(best.CreatedAt) &&
			item.ID > best.ID {
			best = item
		} else if item.CreatedAt.Equal(best.CreatedAt) && item.ID == best.ID && (!item.Active || item.Price != best.Price) {
			// Conflicting records have no reliable ordering.
			best.Active = false
		}
	}
	return best
}
