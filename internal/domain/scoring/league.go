package scoring

import (
	"context"
	"slices"
	"time"

	"cybersport-predictor/internal/platform/common"
)

type LeagueLevel int

const (
	Bronze LeagueLevel = iota
	Silver
	Gold
)

type LeaguePlayer struct {
	User                       common.UserID
	Name                       string
	Available, Played, Correct int
	Level, Next                LeagueLevel
	Place                      int
}

// No promotion on the strength of a single correct pick. Players who
// join mid-season only have polls since their first participation.
func (p LeaguePlayer) Required() int { return max(3, (p.Available+1)/2) }
func (p LeaguePlayer) Accuracy() int { return accuracyPercent(p.Correct, p.Played) }
func (p LeaguePlayer) Rating() int   { return accuracyPercent(p.Correct+2, p.Played+4) }

type LeagueSeason struct {
	Month   time.Time
	Polls   int
	Players []LeaguePlayer
}

type LeagueTable struct {
	Month                                  time.Time
	Polls, Qualified, Participants, Offset int
	Earlier, Complete                      bool
	Mine                                   LeaguePlayer
	Leaders                                []LeaguePlayer
}

type LeagueReader interface {
	League(context.Context, common.ChatID, common.UserID, time.Time, int) (LeagueTable, error)
	Week(context.Context, common.ChatID, common.UserID, time.Time, int) (WeekReport, error)
}

// Two successes and two misses pull very short series towards 50%.
func leagueOrder(a, b LeaguePlayer) int {
	left := int64(a.Correct+2) * int64(b.Played+4)
	right := int64(b.Correct+2) * int64(a.Played+4)
	switch {
	case left > right:
		return -1
	case left < right:
		return 1
	default:
		return 0
	}
}

func assignPlaces(players []LeaguePlayer, final bool) {
	slices.SortStableFunc(players, leagueOrder)
	band := len(players) / 3
	for start := 0; start < len(players); {
		end := start + 1
		for end < len(players) && leagueOrder(players[start], players[end]) == 0 {
			end++
		}
		for i := start; i < end; i++ {
			p := &players[i]
			p.Place = start + 1
			// A tie straddling a boundary moves nobody in that tie.
			if final && end <= band {
				p.Next = min(Gold, p.Level+1)
			}
			if final && start >= len(players)-band {
				p.Next = max(Bronze, p.Level-1)
			}
		}
		start = end
	}
}

// Replay closed months in order. A late correction changes the archive
// and subsequent levels without writing points or snapshots.
func LeagueHistory(seasons []LeagueSeason, user common.UserID, current time.Time, offset int) LeagueTable {
	if len(seasons) == 0 {
		seasons = []LeagueSeason{{Month: current}}
	}
	index := max(0, len(seasons)-1-max(0, offset))
	levels := map[common.UserID]LeagueLevel{}
	joined := false
	var table LeagueTable
	for i, s := range seasons[:index+1] {
		table = LeagueTable{Month: s.Month, Polls: s.Polls, Participants: len(s.Players), Offset: len(seasons) - 1 - i, Earlier: i > 0, Complete: s.Month.Before(current)}
		available := 0
		if joined {
			available = s.Polls
		}
		table.Mine = LeaguePlayer{User: user, Available: available, Level: levels[user], Next: levels[user]}
		rows := make([]LeaguePlayer, 0, len(s.Players))
		for _, p := range s.Players {
			p.Level, p.Next = levels[p.User], levels[p.User]
			if p.User == user {
				joined = true
				table.Mine = p
			}
			if p.Played >= p.Required() {
				rows = append(rows, p)
			}
		}
		assignPlaces(rows, table.Complete)
		table.Qualified = len(rows)
		for _, p := range rows {
			levels[p.User] = p.Next
			if p.User == user {
				table.Mine = p
			}
		}
		table.Leaders = rows[:min(5, len(rows))]
	}
	return table
}
