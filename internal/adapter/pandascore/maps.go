package pandascore

import (
	"context"
	"errors"
	"sort"
	"strconv"

	"cybersport-predictor/internal/domain/competition"
)

type mapGameDTO struct {
	Position int         `json:"position"`
	Status   string      `json:"status"`
	Complete bool        `json:"complete"`
	Forfeit  bool        `json:"forfeit"`
	Map      namedDTO    `json:"map"`
	Scores   []resultDTO `json:"rounds_score"`
}

func (p *Provider) MapScores(ctx context.Context, m competition.Match) ([]competition.MapScore, error) {
	if !p.config.MapScoresEnabled || m.Status != competition.MatchFinished || !m.ParticipantsKnown() || m.Score == nil || !m.Format.IsFinalScore(*m.Score) {
		return nil, nil
	}
	id, e := strconv.ParseInt(m.ExternalID, 10, 64)
	first, e1 := strconv.ParseInt(m.FirstTeam.ExternalID, 10, 64)
	second, e2 := strconv.ParseInt(m.SecondTeam.ExternalID, 10, 64)
	if e != nil || id <= 0 || e1 != nil || e2 != nil || first <= 0 || second <= 0 || first == second {
		return nil, errors.New("invalid map identifiers")
	}
	games, err := fetchPages[mapGameDTO](ctx, p, "/csgo/matches/"+strconv.FormatInt(id, 10)+"/games", -1)
	if err != nil {
		return nil, err
	}
	results := mapGameScores(games, first, second)
	if !competition.CompleteMaps(results, m.Score) {
		return nil, nil
	}
	return results, nil
}
func mapGameScores(games []mapGameDTO, first, second int64) []competition.MapScore {
	sort.Slice(games, func(i, j int) bool { return games[i].Position < games[j].Position })
	var out []competition.MapScore
	for _, game := range games {
		if game.Status != "finished" || !game.Complete || game.Forfeit {
			continue
		}
		a, aOK := resultFor(game.Scores, first)
		b, bOK := resultFor(game.Scores, second)
		if !aOK || !bOK || a == b {
			continue
		}
		out = append(out, competition.MapScore{Position: game.Position, Name: game.Map.Name, First: a, Second: b})
	}
	return out
}
