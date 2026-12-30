package pandascore

import (
	"encoding/json"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

func TestDotaEmbeddedGames(t *testing.T) {
	const raw = `{"id":7,"status":"finished","number_of_games":2,"opponents":[{"opponent":{"id":2}},{"opponent":{"id":1}}],"results":[{"team_id":2,"score":1},{"team_id":1,"score":1}],"games":[
 {"id":22,"match_id":7,"position":2,"winner":{"type":"Team","id":1},"finished":true,"status":"finished","forfeit":false,"length":1850},
 {"id":21,"match_id":7,"position":1,"winner":{"type":"Team","id":2},"finished":true,"status":"finished","forfeit":false,"length":null}]}`
	decode := func(payload string) matchDTO {
		var dto matchDTO
		if err := json.Unmarshal([]byte(payload), &dto); err != nil {
			t.Fatal(err)
		}
		return dto
	}
	dto := decode(raw)
	m := mapMatch(dto, competition.GameDota2)
	if len(m.GameResults) != 2 || m.GameResults[0].WinnerExternalID != "2" || m.GameResults[1].DurationSeconds != 1850 || len(m.Maps) != 0 {
		t.Fatal("incorrect Dota game attribution")
	}
	if len(mapMatch(dto, competition.GameCS2).GameResults) != 0 {
		t.Fatal("cross-game details")
	}
	for _, change := range [][2]string{{`"match_id":7`, `"match_id":8`}, {`"position":2`, `"position":1`}, {`"id":22`, `"id":21`}, {`"Team"`, `"Player"`}, {`"forfeit":false`, `"forfeit":true`}, {`"length":1850`, `"length":"bad"`}, {`"Team","id":1`, `"Team","id":2`}, {`"Team","id":1`, `"Team","id":3`}} {
		bad := mapMatch(decode(strings.Replace(raw, change[0], change[1], 1)), competition.GameDota2)
		if len(bad.GameResults) != 0 || bad.Score == nil || bad.Score.String() != "1:1" {
			t.Fatal("invalid game details affected series", change)
		}
	}
}

func TestDotaGameSeriesOrder(t *testing.T) {
	for _, tc := range []struct {
		size  int
		wins  string
		valid bool
	}{
		{1, "a", true}, {2, "ba", true}, {3, "aba", true}, {3, "aab", false}, {5, "ababa", true}, {5, "aaabb", false},
	} {
		kind := competition.BestOf
		if tc.size == 2 {
			kind = competition.FixedMaps
		}
		format, _ := competition.NewSeriesFormat(kind, tc.size)
		m := competition.Match{Format: format, Status: competition.MatchFinished, FirstTeam: &competition.Team{ExternalID: "a"}, SecondTeam: &competition.Team{ExternalID: "b"}, Score: &competition.MatchScore{First: strings.Count(tc.wins, "a"), Second: strings.Count(tc.wins, "b")}}
		var games []competition.GameResult
		for i, winner := range tc.wins {
			games = append(games, competition.GameResult{ExternalID: tc.wins[i:], WinnerExternalID: string(winner)})
		}
		for range 2 {
			if m.ConfirmGames(games) != tc.valid {
				t.Fatal(tc.wins)
			}
			m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
			m.Score.First, m.Score.Second = m.Score.Second, m.Score.First
		}
	}
}
