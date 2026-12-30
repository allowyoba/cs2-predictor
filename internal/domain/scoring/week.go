package scoring

import (
	"time"

	"cybersport-predictor/internal/domain/competition"
)

type WeekPick struct {
	Game           competition.GameCode
	PlayedAt       time.Time
	Correct, Upset bool
}

type WeekReport struct {
	Start, End                                  time.Time
	Earlier                                     bool
	Predictions, Correct, Upsets, Streak, Games int
}

type WeekGoal struct {
	Name             string
	Progress, Target int
	Achieved         bool
}

func WeekBounds(now time.Time, zone *time.Location, offset int) (time.Time, time.Time) {
	d := now.In(zone)
	monday := time.Date(d.Year(), d.Month(), d.Day()-(int(d.Weekday())+6)%7, 0, 0, 0, 0, zone).AddDate(0, 0, -7*offset)
	return monday, monday.AddDate(0, 0, 7)
}

func (w *WeekReport) Count(picks []WeekPick) {
	*w = WeekReport{Start: w.Start, End: w.End, Earlier: w.Earlier}
	games := map[competition.GameCode]bool{}
	streak := 0
	for _, p := range picks {
		if p.PlayedAt.Before(w.Start) || !p.PlayedAt.Before(w.End) {
			continue
		}
		w.Predictions++
		if p.Game == competition.GameCS2 || p.Game == competition.GameDota2 {
			games[p.Game] = true
		}
		if !p.Correct {
			streak = 0
			continue
		}
		w.Correct++
		streak++
		w.Streak = max(w.Streak, streak)
		if p.Upset {
			w.Upsets++
		}
	}
	w.Games = len(games)
}

func (w WeekReport) Goals() []WeekGoal {
	return []WeekGoal{
		{"activity", w.Predictions, 5, w.Predictions >= 5},
		{"accuracy", accuracyPercent(w.Correct, w.Predictions), 60, w.Predictions >= 5 && w.Correct*5 >= 3*w.Predictions},
		{"upset", w.Upsets, 1, w.Upsets >= 1},
		{"streak", w.Streak, MinAwardStreak, w.Streak >= MinAwardStreak},
		{"both", w.Games, 2, w.Games >= 2},
	}
}
