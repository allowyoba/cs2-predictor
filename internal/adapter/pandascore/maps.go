package pandascore

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
	"sort"
	"strconv"
	"time"
)

type mapGameDTO struct {
	Position int         `json:"position"`
	Status   string      `json:"status"`
	Complete bool        `json:"complete"`
	Forfeit  bool        `json:"forfeit"`
	Map      namedDTO    `json:"map"`
	Scores   []resultDTO `json:"rounds_score"`
}
type mapsCacheEntry struct {
	Results []competition.MapScore
	Until   time.Time
}

func (p *Provider) mapScores(ctx context.Context, m competition.Match) []competition.MapScore {
	if !p.config.MapScoresEnabled || m.Status != competition.MatchFinished || !m.ParticipantsKnown() {
		return nil
	}
	p.mapsMu.Lock()
	defer p.mapsMu.Unlock()
	now := p.now()
	for id, cached := range p.maps {
		if !now.Before(cached.Until) {
			delete(p.maps, id)
		}
	}
	if cached, ok := p.maps[m.ID]; ok && now.Before(cached.Until) {
		return cached.Results
	}
	games, err := fetchPages[mapGameDTO](ctx, p, "/csgo/matches/"+m.ExternalID+"/games", -1)
	ttl := 15 * time.Minute
	var results []competition.MapScore
	if err != nil {
		p.log.Warn("map scores unavailable", "matchId", m.ID.Value, "error", err)
		ttl = time.Hour
	} else {
		first, err1 := strconv.ParseInt(m.FirstTeam.ExternalID, 10, 64)
		second, err2 := strconv.ParseInt(m.SecondTeam.ExternalID, 10, 64)
		if err1 == nil && err2 == nil {
			results = mapGameScores(games, first, second)
		}
		if m.Score != nil && len(results) == m.Score.First+m.Score.Second {
			ttl = 24 * time.Hour
		}
	}
	if p.maps == nil {
		p.maps = map[common.MatchID]mapsCacheEntry{}
	}
	p.maps[m.ID] = mapsCacheEntry{Results: results, Until: now.Add(ttl)}
	return results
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
		if !aOK || !bOK || a < 0 || b < 0 || a == b {
			continue
		}
		out = append(out, competition.MapScore{Position: game.Position, Name: game.Map.Name, First: a, Second: b})
	}
	return out
}

func resultFor(results []resultDTO, id int64) (int, bool) {
	for _, r := range results {
		if r.TeamID == id {
			return r.Score, true
		}
	}
	return 0, false
}

func (p *Provider) optionalMapScores(ctx context.Context, m competition.Match, game competition.GameCode) []competition.MapScore {
	if game != competition.GameCS2 {
		return nil
	}
	return p.mapScores(ctx, m)
}
