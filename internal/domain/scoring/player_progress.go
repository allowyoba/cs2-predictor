package scoring

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

const ProgressDays = 70

type PlayerProgressReader interface {
	PlayerProgress(context.Context, *common.ChatID, common.UserID, competition.GameCode, time.Time) (PlayerProgress, error)
}

type ProgressDay struct {
	Date        string `json:"date"`
	Predictions int    `json:"predictions"`
	Correct     int    `json:"correct"`
	Exact       int    `json:"exact"`
	Points      int    `json:"points"`
	Rank        int    `json:"rank,omitempty"`
}

type PlayerRecords struct {
	Predictions int    `json:"predictions"`
	ActiveDays  int    `json:"active_days"`
	LongestRun  int    `json:"longest_run"`
	ExactRun    int    `json:"exact_run"`
	BestDay     string `json:"best_day,omitempty"`
	BestPoints  int    `json:"best_points"`
}

type PlayerProgress struct {
	Timezone string        `json:"timezone"`
	Records  PlayerRecords `json:"records"`
	Days     []ProgressDay `json:"days"`
}

// ProgressBoard accumulates daily or match contributions before ranking the entire batch.
type ProgressBoard map[common.UserID]UserStanding

func (b ProgressBoard) Add(user common.UserID, points, exact, played int, tiebreak bool) {
	row := b[user]
	row.UserID = user
	row.Points += points
	row.ExactPredictions += exact
	row.Predictions += played
	row.ExactTiebreak = tiebreak
	b[user] = row
}

func (b ProgressBoard) Standings() []UserStanding {
	rows := make([]UserStanding, 0, len(b))
	for _, row := range b {
		rows = append(rows, row)
	}
	return denseRankInPlace(rows)
}

// A day before the first pick has no position. On quiet days competitors can still move it.
func (b ProgressBoard) Place(user common.UserID) int {
	if _, ok := b[user]; !ok {
		return 0
	}
	for _, row := range b.Standings() {
		if row.UserID == user {
			return row.Rank
		}
	}
	return 0
}
