package pandascore

import "testing"

func TestMapScoresUseTeamIDsAndSkipIncompleteGames(t *testing.T) {
	games := []mapGameDTO{
		{Position: 2, Status: "finished", Complete: true, Map: namedDTO{Name: "Nuke"}, Scores: []resultDTO{{TeamID: 2, Score: 10}, {TeamID: 1, Score: 13}}},
		{Position: 1, Status: "finished", Complete: true, Map: namedDTO{Name: "Dust2"}, Scores: []resultDTO{{TeamID: 1, Score: 13}, {TeamID: 2, Score: 7}}},
		{Position: 3, Status: "finished", Complete: false, Scores: []resultDTO{{TeamID: 1, Score: 13}, {TeamID: 2, Score: 0}}},
	}
	got := mapGameScores(games, 1, 2)
	if len(got) != 2 || got[0].Name != "Dust2" || got[1].First != 13 || got[1].Second != 10 {
		t.Fatalf("maps: %+v", got)
	}
}
