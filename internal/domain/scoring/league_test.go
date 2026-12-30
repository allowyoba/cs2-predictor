package scoring

import (
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestSeasonProgressAndCorrections(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	player := func(id int64, available, played, correct int) LeaguePlayer {
		return LeaguePlayer{User: common.UserID{Value: id}, Available: available, Played: played, Correct: correct}
	}
	a, b, c := player(1, 8, 7, 6), player(2, 8, 8, 4), player(3, 8, 5, 0)
	late, short := player(4, 4, 3, 2), player(5, 8, 3, 3)
	seasons := []LeagueSeason{
		{Month: start, Polls: 8, Players: []LeaguePlayer{a, b, c, late, short}},
		{Month: start.AddDate(0, 1, 0), Polls: 8, Players: []LeaguePlayer{a, b, c}},
		{Month: start.AddDate(0, 2, 0), Polls: 8, Players: []LeaguePlayer{player(1, 8, 7, 0), b, player(3, 8, 5, 5)}},
		{Month: start.AddDate(0, 3, 0), Polls: 8, Players: []LeaguePlayer{a, b, c}},
	}
	report := func(p LeaguePlayer, offset int) LeagueTable {
		return LeagueHistory(seasons, p.User, seasons[3].Month, offset)
	}
	if r := report(a, 3); r.Mine.Level != Bronze || r.Mine.Next != Silver || r.Mine.Place != 1 || r.Qualified != 4 || r.Participants != 5 || r.Earlier {
		t.Fatal("qualification or promotion")
	}
	if r := report(a, 2); r.Mine.Next != Gold {
		t.Fatal("second promotion")
	}
	if r := report(a, 1); r.Mine.Next != Silver || r.Mine.Level != Gold || r.Mine.Place != 3 {
		t.Fatal("demotion")
	}
	if r := report(a, 0); r.Mine.Level != Silver || r.Mine.Next != Silver || r.Complete {
		t.Fatal("current month moved early")
	}
	if r := report(late, 3); r.Mine.Place == 0 || r.Mine.Required() != 3 {
		t.Fatal("newcomer penalized for earlier polls")
	}
	if r := report(short, 3); r.Mine.Place != 0 || r.Mine.Required() != 4 || r.Mine.Next != Bronze {
		t.Fatal("small sample entered")
	}
	seasons[0].Players[0] = player(1, 8, 7, 0)
	if r := report(a, 0); r.Mine.Level != Bronze {
		t.Fatal("late correction missing")
	}
}

func TestLeagueBoundaryTieAndSmallField(t *testing.T) {
	rows := []LeaguePlayer{{Played: 3, Correct: 3}, {Played: 3, Correct: 3}, {Played: 3, Correct: 1, Level: Silver, Next: Silver}}
	assignPlaces(rows, true)
	if rows[0].Next != Bronze || rows[1].Next != Bronze || rows[0].Place != rows[1].Place || rows[2].Next != Bronze {
		t.Fatal("tie broken arbitrarily")
	}
	rows = rows[1:]
	assignPlaces(rows, true)
	if rows[0].Next != Bronze {
		t.Fatal("unopposed promotion")
	}
	small, big := LeaguePlayer{Played: 3, Correct: 3}, LeaguePlayer{Played: 25, Correct: 20}
	if leagueOrder(big, small) >= 0 || small.Rating() >= big.Rating() {
		t.Fatal("short sample dominates")
	}
}

func TestWeekBoundariesAndBadges(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	start, end := WeekBounds(time.Date(2026, 3, 29, 23, 20, 0, 0, zone), zone, 0)
	if start.Weekday() != time.Monday || end.Hour() != 0 || end.Sub(start) != 167*time.Hour {
		t.Fatal("week is not calendar based")
	}
	w := WeekReport{Start: start, End: end}
	picks := []WeekPick{{PlayedAt: start.Add(-time.Second), Correct: true, Upset: true}}
	for i := range 5 {
		pick := WeekPick{Game: competition.GameCS2, PlayedAt: start.Add(time.Duration(i) * time.Hour), Correct: i < 3, Upset: i == 1}
		if i == 4 {
			pick.Game = competition.GameDota2
		}
		picks = append(picks, pick)
	}
	picks = append(picks, WeekPick{PlayedAt: end, Correct: true})
	w.Count(picks)
	if w.Predictions != 5 || w.Streak != 3 || w.Upsets != 1 || w.Correct != 3 || w.Games != 2 {
		t.Fatal("week scope")
	}
	for _, goal := range w.Goals() {
		if !goal.Achieved {
			t.Errorf("missing badge %s", goal.Name)
		}
	}
	w.Count(picks[1:2])
	for _, goal := range w.Goals() {
		if goal.Achieved {
			t.Errorf("stale badge %s", goal.Name)
		}
	}
}

func TestLeagueKeepsFiveLeadersAndSeparatePersonalRank(t *testing.T) {
	month := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := LeagueSeason{Month: month, Polls: 6}
	for i := 1; i <= 6; i++ {
		s.Players = append(s.Players, LeaguePlayer{User: common.UserID{Value: int64(i)}, Played: 6, Available: 6, Correct: 6 - i})
	}
	r := LeagueHistory([]LeagueSeason{s}, s.Players[5].User, month, 0)
	if len(r.Leaders) != 5 || r.Leaders[4].Place != 5 || r.Mine.Place != 6 {
		t.Fatal("leader cutoff changed personal rank")
	}
}
