package common

import (
	"context"
	"time"
)

// AIComparison uses only settled matches predicted by both participants.
type AIComparison struct {
	Delta       int `json:"delta"`
	Common      int `json:"common"`
	Points      int `json:"points"`
	Exact       int `json:"exact"`
	Correct     int `json:"correct"`
	Predictions int `json:"predictions"`
}
type AIComparisonsByChat map[ChatID]*AIComparison

func (comparisons AIComparisonsByChat) Total() *AIComparison {
	var total *AIComparison
	for _, comparison := range comparisons {
		if total == nil {
			total = &AIComparison{}
		}
		total.Delta += comparison.Delta
		total.Common += comparison.Common
		total.Points += comparison.Points
		total.Predictions += comparison.Predictions
		total.Correct += comparison.Correct
		total.Exact += comparison.Exact
	}
	return total
}

type AIForecast struct {
	PredictedAt *time.Time `json:"predicted_at,omitempty"`
	Confidence  *int       `json:"confidence,omitempty"`
	ReasonEN    string     `json:"reason_en,omitempty"`
	Facts       []string   `json:"facts,omitempty"`
	Missing     []string   `json:"missing,omitempty"`
	Model       string     `json:"model"`
	Score       string     `json:"score"`
	Reason      string     `json:"reason"`
}

// AIStandings keeps the benchmark outside the human leaderboard.
type AIStandings struct {
	Summary AIComparison
	Users   map[UserID]*AIComparison
}

type AIStateReader interface {
	AIStates(context.Context, UserID, []PollID) (map[PollID]AIState, error)
}

type AIState struct {
	Status string `json:"status"`
}
type AIQualityGroup struct {
	ScoredPolls     int    `json:"scored_polls,omitempty"`
	Game            string `json:"game"`
	Format          string `json:"format"`
	Predictions     int    `json:"predictions"`
	Exact           int    `json:"exact"`
	Correct         int    `json:"correct"`
	Points          int    `json:"points"`
	ConfidenceCount int    `json:"confidence_count"`
	ConfidenceSum   int    `json:"confidence_sum"`
}
type AIConfidenceBin struct {
	From  int `json:"from"`
	To    int `json:"to"`
	Count int `json:"count"`
	Exact int `json:"exact"`
}
type AIQualityHorizon struct {
	Window string `json:"window"`
	Count  int    `json:"count"`
	Exact  int    `json:"exact"`
}

type AIQuality struct {
	Horizons   []AIQualityHorizon `json:"horizons"`
	Groups     []AIQualityGroup   `json:"groups"`
	Confidence []AIConfidenceBin  `json:"confidence"`
}
