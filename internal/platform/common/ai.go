package common

// AIComparison uses only settled matches predicted by both participants.
type AIComparison struct {
	Delta       int `json:"delta"`
	Common      int `json:"common"`
	Points      int `json:"points"`
	Exact       int `json:"exact"`
	Correct     int `json:"correct"`
	Predictions int `json:"predictions"`
}
type AIForecast struct {
	Confidence *int     `json:"confidence,omitempty"`
	ReasonEN   string   `json:"reason_en,omitempty"`
	Facts      []string `json:"facts,omitempty"`
	Missing    []string `json:"missing,omitempty"`
	Model      string   `json:"model"`
	Score      string   `json:"score"`
	Reason     string   `json:"reason"`
}

// AIStandings keeps the benchmark outside the human leaderboard.
type AIStandings struct {
	Summary AIComparison
	Users   map[UserID]*AIComparison
}
