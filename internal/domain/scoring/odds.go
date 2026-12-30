package scoring

import (
	"context"
	"cybersport-predictor/internal/platform/common"
)

type OddsLeaderboard interface {
	OddsLeaderboard(context.Context, common.ChatID, common.EventID) ([]UserStanding, error)
}
