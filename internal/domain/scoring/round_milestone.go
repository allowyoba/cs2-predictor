package scoring

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"time"
)

const (
	MilestoneCorrect = "correct"
	MilestoneGold    = "gold"
)

// RoundMilestone returns the highest round threshold crossed.
func RoundMilestone(before, after, first int) int {
	reached := 0
	for scale := first; scale > 0 && scale <= after; {
		for _, multiplier := range []int{1, 2, 5} {
			if scale > after/multiplier {
				break
			}
			value := scale * multiplier
			if value > before {
				reached = value
			}
		}
		if scale > after/10 {
			break
		}
		scale *= 10
	}
	return reached
}

// RoundMilestoneRepository advances a serialized high-water mark in the settlement transaction.
type RoundMilestoneRepository interface {
	AdvanceMilestone(context.Context, common.ChatID, common.UserID, string, time.Time) (int, error)
}
