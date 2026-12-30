package scoring

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"time"
)

type TeamForm struct {
	Mine    UserStanding
	Leaders []UserStanding
}

type TeamFormReader interface {
	TeamForm(context.Context, common.ChatID, common.UserID, common.TeamID, time.Time) (TeamForm, error)
}
