package pandascore

import (
	"encoding/json"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

func TestFinishedProviderScoreRequiresTwoFinalValues(t *testing.T) {
	for _, tc := range []struct {
		name, results, want string
		games               int
		firstTo, forfeit    bool
	}{
		{name: "incomplete row", games: 3, results: `[{"team_id":1,"score":2},{"team_id":2}]`},
		{name: "null", games: 3, results: `[{"team_id":2,"score":null},{"team_id":1,"score":2}]`},
		{name: "negative", games: 3, results: `[{"team_id":1,"score":2},{"team_id":2,"score":-1}]`},
		{name: "conflict", games: 3, results: `[{"team_id":2,"score":1},{"team_id":1,"score":2},{"team_id":2,"score":0}]`},
		{name: "duplicate same score", games: 3, results: `[{"team_id":2,"score":1},{"team_id":1,"score":2},{"team_id":2,"score":1}]`, want: "2:1"},
		{name: "unrelated opponent", games: 3, results: `[{"team_id":1,"score":2},{"team_id":3,"score":1}]`},
		{name: "unfinished", games: 5, results: `[{"team_id":1,"score":2},{"team_id":2,"score":1}]`},
		{name: "tied best of", games: 3, results: `[{"team_id":1,"score":2},{"team_id":2,"score":2}]`},
		{name: "empty", games: 2, results: `[{"team_id":1,"score":0},{"team_id":2,"score":0}]`},
		{name: "one map", games: 1, results: `[{"team_id":2,"score":1},{"team_id":1,"score":0}]`, want: "0:1"},
		{name: "fixed maps draw", games: 2, results: `[{"team_id":2,"score":1},{"team_id":1,"score":1}]`, want: "1:1"},
		{name: "explicit zero", games: 3, results: `[{"team_id":1,"score":2},{"team_id":2,"score":0}]`, want: "2:0"},
		{name: "full series", games: 5, results: `[{"team_id":1,"score":2},{"team_id":2,"score":3}]`, want: "2:3"},
		{name: "first to", firstTo: true, games: 4, results: `[{"team_id":2,"score":3},{"team_id":1,"score":4}]`, want: "4:3"},
		{name: "technical", games: 5, forfeit: true, results: `[{"team_id":2,"score":0},{"team_id":1,"score":1}]`, want: "1:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dto := matchDTO{
				Status: "finished", NumberOfGames: &tc.games, Forfeit: tc.forfeit,
				Opponents: []opponentDTO{{Opponent: &namedDTO{ID: 2, Name: "B"}}, {Opponent: &namedDTO{ID: 1, Name: "A"}}},
			}
			if tc.firstTo {
				dto.MatchType = strPtr("first_to")
			}
			if err := json.Unmarshal([]byte(tc.results), &dto.Results); err != nil {
				t.Fatal(err)
			}
			out := mapMatch(dto, competition.GameCS2)
			if tc.forfeit != (out.Status == competition.MatchForfeit) || !tc.forfeit && out.Status != competition.MatchFinished {
				t.Fatal("unexpected match status")
			}
			if out.Score == nil {
				if tc.want != "" {
					t.Fatal("lost complete score")
				}
			} else if out.Score.String() != tc.want {
				t.Fatal("accepted incorrect score")
			}
		})
	}
}

func TestMapScoreRequiresExplicitRoundCounts(t *testing.T) {
	var games []mapGameDTO
	if err := json.Unmarshal([]byte(`[
		{"position":1,"status":"finished","complete":true,"rounds_score":[{"team_id":1,"score":13},{"team_id":2,"score":null}]},
		{"position":2,"status":"finished","complete":true,"rounds_score":[{"team_id":1,"score":13},{"team_id":2,"score":0}]},
		{"position":3,"status":"finished","complete":true,"rounds_score":[{"team_id":1,"score":13},{"team_id":2,"score":1},{"team_id":1,"score":10}]}
	]`), &games); err != nil {
		t.Fatal(err)
	}
	got := mapGameScores(games, 1, 2)
	if len(got) != 1 || got[0].Position != 2 || got[0].Second != 0 {
		t.Fatal("invalid or dropped map score")
	}
}

func TestScoreRequiresKnownOpponents(t *testing.T) {
	results := []resultDTO{{TeamID: 1, Score: new(1)}, {TeamID: 0, Score: new(0)}}
	dto := matchDTO{Status: "finished", Results: results}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 1)
	for _, ids := range [][2]int64{{0, 1}, {1, 1}} {
		if finalSeriesScore(dto, []namedDTO{{ID: ids[0]}, {ID: ids[1]}}, format) != nil {
			t.Fatal("unknown or repeated opponent produced a score")
		}
	}
}
