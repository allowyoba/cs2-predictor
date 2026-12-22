package scoring

import "time"

// Activity is a deployment-wide snapshot without voter or group identifiers.
type Activity struct {
	At                  time.Time
	Windows             [3]ActivityWindow
	Reminders, Answered int
}

type ActivityWindow struct {
	Days                                         int
	Players, First, Predictions, Closed, Settled int
	Eligible, Returned                           int
	OptIns, OptOuts                              int
}

func (w ActivityWindow) PerPlayer() float64 {
	if w.Players == 0 {
		return 0
	}
	return float64(w.Predictions) / float64(w.Players)
}
