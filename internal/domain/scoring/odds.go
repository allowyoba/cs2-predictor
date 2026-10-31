package scoring

import (
	"context"
	"cs2predictor/internal/platform/common"
)

type OddsLeaderboard interface {
	OddsLeaderboard(context.Context, common.ChatID, common.EventID) ([]UserStanding, error)
}
