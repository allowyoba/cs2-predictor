package scoring

import (
	"context"
	"time"

	"cybersport-predictor/internal/platform/common"
)

type FinalStageWindow struct {
	Deadline   time.Time
	Matches    int
	StageThree bool
}

type FinalStageCatalog interface {
	FinalStageWindow(context.Context, common.EventID) (FinalStageWindow, error)
}

type MajorFinalStore interface {
	MajorFinalEnabled(context.Context, common.ChatID, common.EventID) (bool, error)
	SetMajorFinalEnabled(context.Context, common.ChatID, common.EventID, bool) error
	MajorFinalReady(context.Context, common.ChatID, common.EventID) (bool, error)
	MajorFinalBlockers(context.Context, common.ChatID, common.EventID) ([]MajorFinalBlocker, error)
	ReplaceFinalMVPs(context.Context, common.ChatID, common.EventID, []common.UserID) error
	FinalMVPs(context.Context, common.UserID) ([]FinalMVP, error)
}

type MajorFinalLayout int

const (
	MajorFinalCompact MajorFinalLayout = iota
	MajorFinalFull
	MajorFinalFocus
)

type MajorFinalFormatStore interface {
	MajorFinalLayout(context.Context, common.ChatID, common.EventID) (MajorFinalLayout, error)
	SetMajorFinalLayout(context.Context, common.ChatID, common.EventID, MajorFinalLayout) (bool, error)
}

type FinalMVP struct {
	EventName string
	ChatTitle string
}

func ForMajorFinal(id common.EventID) StatsPeriod {
	period := ForEvent(id)
	period.MajorFinal = true
	return period
}

type MajorFinalBlocker struct {
	Stage         string
	Match         string
	PollMessageID *int64
	TopicID       *int64
	Unmapped      bool
}
