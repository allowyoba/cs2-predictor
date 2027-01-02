package oddsmodel

import (
	"encoding/json"
	"io"
	"time"

	"cybersport-predictor/internal/domain/competition"
)

type trainingExample struct {
	StartsAt     time.Time              `json:"starts_at"`
	AvailableAt  time.Time              `json:"available_at"`
	Format       competition.SeriesKind `json:"format"`
	Size         int                    `json:"size"`
	First        int                    `json:"first"`
	Second       int                    `json:"second"`
	MapChance    float64                `json:"map_chance"`
	RecentChance float64                `json:"recent_map_chance"`
	FirstMaps    int                    `json:"first_maps"`
	SecondMaps   int                    `json:"second_maps"`
	MarketPrices map[string]int         `json:"market_prices,omitempty"`
	FreshMarket  bool                   `json:"fresh_market"`
}

// ExportTraining writes a chronological JSONL stream of prematch features and separately observed labels.
func ExportTraining(w io.Writer, history []Match, since time.Time) error {
	encoder := json.NewEncoder(w)
	var writeErr error
	replayPrematch(history, since, func(match Match, rating model) {
		if writeErr != nil {
			return
		}
		recentFirst, recentSecond := rating.recent[match.First], rating.recent[match.Second]
		prices := match.prematchPrices(match.Format.PossibleScores())
		writeErr = encoder.Encode(trainingExample{
			StartsAt: match.StartedAt, AvailableAt: match.AvailableAt, Format: match.Format.Kind,
			Size: match.Format.Size, First: match.Final.First, Second: match.Final.Second,
			MapChance: rating.mapProbability(match), RecentChance: logistic(recentFirst.strength - recentSecond.strength),
			FirstMaps: rating.teams[match.First].maps, SecondMaps: rating.teams[match.Second].maps,
			MarketPrices: prices, FreshMarket: prices != nil && match.hasFreshMarket(),
		})
	})
	return writeErr
}
