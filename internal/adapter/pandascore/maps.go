package pandascore

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"errors"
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
	key := m.ID.Value.String() + ":" + m.FirstTeam.ID.Value.String() + ":" + m.SecondTeam.ID.Value.String()
	if m.Score != nil {
		key += ":" + m.Score.String()
	}
	result, _, _ := p.mapsFetch.Do(key, func() (any, error) {
		now := p.now()
		if cached, ok := p.cachedMapScores(key, now); ok {
			return cached, nil
		}
		return p.fetchMapScores(ctx, m, key, now), nil
	})
	scores, _ := result.([]competition.MapScore)
	return scores
}

func (p *Provider) cachedMapScores(key string, now time.Time) ([]competition.MapScore, bool) {
	p.mapsMu.Lock()
	defer p.mapsMu.Unlock()
	for cachedKey, cached := range p.maps {
		if !now.Before(cached.Until) {
			delete(p.maps, cachedKey)
		}
	}
	cached, ok := p.maps[key]
	return cached.Results, ok
}

func (p *Provider) fetchMapScores(ctx context.Context, m competition.Match, key string, now time.Time) []competition.MapScore {
	games, err := fetchPages[mapGameDTO](ctx, p, "/csgo/matches/"+m.ExternalID+"/games", -1)
	ttl := 15 * time.Minute
	var results []competition.MapScore
	if err != nil {
		if !errors.Is(err, ErrRequestBudget) {
			p.log.Warn("map scores unavailable", "error", err)
		}
		ttl = time.Hour
	} else {
		first, err1 := strconv.ParseInt(m.FirstTeam.ExternalID, 10, 64)
		second, err2 := strconv.ParseInt(m.SecondTeam.ExternalID, 10, 64)
		if err1 == nil && err2 == nil {
			results = mapGameScores(games, first, second)
		}
		if completeMaps(results, m.Score) {
			ttl = 24 * time.Hour
		} else {
			results = nil
		}
	}
	p.mapsMu.Lock()
	defer p.mapsMu.Unlock()
	if p.maps == nil {
		p.maps = map[string]mapsCacheEntry{}
	}
	p.maps[key] = mapsCacheEntry{Results: results, Until: now.Add(ttl)}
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
		if !aOK || !bOK || a == b {
			continue
		}
		out = append(out, competition.MapScore{Position: game.Position, Name: game.Map.Name, First: a, Second: b})
	}
	return out
}

func (p *Provider) optionalMapScores(ctx context.Context, m competition.Match, game competition.GameCode) []competition.MapScore {
	if game != competition.GameCS2 {
		return nil
	}
	return p.mapScores(ctx, m)
}

// Only a complete snapshot may replace previously confirmed maps.
func completeMaps(maps []competition.MapScore, score *competition.MatchScore) bool {
	if score == nil || len(maps) == 0 || len(maps) != score.First+score.Second {
		return false
	}
	var wins competition.MatchScore
	for i, m := range maps {
		if m.Position != i+1 || m.First < 0 || m.Second < 0 || m.First == m.Second {
			return false
		}
		if m.First > m.Second {
			wins.First++
		} else {
			wins.Second++
		}
	}
	return wins == *score
}
