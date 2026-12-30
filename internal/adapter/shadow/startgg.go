package shadow

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/quota"
)

type setEvidence struct {
	ID    int64
	Slots []struct {
		Entrant  struct{ ID int64 }
		Standing struct {
			Stats struct{ Score struct{ Value *int } }
		}
	}
	Games []struct {
		ID, WinnerID int64
		OrderNum     int
	}
}

// CompareSet only checks agreement. Identity, finality and forfeits require separate confirmation.
func (c Client) CompareSet(ctx context.Context, key string, account quota.Allowance, setID int64, entrants [2]int64, format competition.SeriesFormat, score competition.MatchScore) (bool, error) {
	if key == "" || setID <= 0 || entrants[0] <= 0 || entrants[1] <= 0 || entrants[0] == entrants[1] || format.Size < 1 || format.Size > 5 || !format.IsFinalScore(score) {
		return false, ErrInvalid
	}
	payload := struct {
		Query     string           `json:"query"`
		Variables map[string]int64 `json:"variables"`
	}{Query: `query Compare($setId:ID!){set(id:$setId){id slots{entrant{id} standing{stats{score{value}}}} games{id orderNum winnerId}}}`, Variables: map[string]int64{"setId": setID}}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.start.gg/gql/alpha", bytes.NewReader(body))
	if err != nil {
		return false, ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	data, err := c.fetch(ctx, req, quota.Request{Provider: "START.GG", Units: 1, Objects: 1000, MaxBytes: 128 << 10, Account: account})
	if err != nil {
		return false, err
	}
	var result struct {
		Errors []json.RawMessage
		Data   struct{ Set setEvidence }
	}
	if json.Unmarshal(data, &result) != nil || len(result.Errors) > 0 || result.Data.Set.ID != setID {
		return false, ErrInvalid
	}
	return result.Data.Set.matches(entrants, format, score), nil
}

func (s setEvidence) matches(entrants [2]int64, format competition.SeriesFormat, score competition.MatchScore) bool {
	if len(s.Slots) != 2 || len(s.Games) != score.First+score.Second {
		return false
	}
	expected := map[int64]int{entrants[0]: score.First, entrants[1]: score.Second}
	for _, slot := range s.Slots {
		value := slot.Standing.Stats.Score.Value
		want, ok := expected[slot.Entrant.ID]
		if !ok || value == nil || *value != want {
			return false
		}
		delete(expected, slot.Entrant.ID)
	}
	seen := make(map[int64]bool)
	var tally competition.MatchScore
	for i, g := range s.Games {
		if g.OrderNum != i+1 || g.ID <= 0 || seen[g.ID] || format.IsFinalScore(tally) {
			return false
		}
		seen[g.ID] = true
		switch g.WinnerID {
		case entrants[0]:
			tally.First++
		case entrants[1]:
			tally.Second++
		default:
			return false
		}
	}
	return tally == score
}
