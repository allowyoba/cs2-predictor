package chat

import (
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type PointsScope struct {
	Game      competition.GameCode
	EventID   common.EventID
	EventName string
	Mode      competition.PointsMode
}
