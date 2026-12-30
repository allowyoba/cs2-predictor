package pandascore

import (
	"encoding/json"
	"strconv"

	"cybersport-predictor/internal/domain/competition"
)

type embeddedGame struct {
	ID       int64
	MatchID  int64 `json:"match_id"`
	Position int
	Status   string
	Finished bool
	Forfeit  *bool
	Length   int
	Winner   struct {
		ID   int64
		Type string
	}
}

func (g embeddedGame) confirmsWinner(matchID int64) bool {
	return matchID > 0 && g.MatchID == matchID && g.ID > 0 && g.Finished && g.Status == "finished" && g.Forfeit != nil && !*g.Forfeit && g.Winner.Type == "Team" && g.Winner.ID > 0
}

// Decode separately so malformed optional details cannot reject the match list.
func dotaGames(dto matchDTO, m competition.Match) []competition.GameResult {
	var games []embeddedGame
	if len(dto.Games) == 0 || json.Unmarshal(dto.Games, &games) != nil {
		return nil
	}
	count := m.Score.First + m.Score.Second
	if count > len(games) {
		return nil
	}
	results := make([]competition.GameResult, count)
	seen := map[int64]bool{}
	for _, g := range games {
		if g.Status == "not_played" && g.Position > count && !g.Finished && g.Winner.ID == 0 {
			continue
		}
		if !g.confirmsWinner(dto.ID) || seen[g.ID] || g.Position < 1 || g.Position > count || results[g.Position-1].ExternalID != "" {
			return nil
		}
		seen[g.ID] = true
		results[g.Position-1] = competition.GameResult{ExternalID: strconv.FormatInt(g.ID, 10), WinnerExternalID: strconv.FormatInt(g.Winner.ID, 10), DurationSeconds: max(0, g.Length)}
	}
	if !m.ConfirmGames(results) {
		return nil
	}
	return results
}
