package httpapi

import (
	"context"
	"net/http"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type personalPlayoffsReader interface {
	PersonalPlayoffs(context.Context, common.UserID, competition.GameCode, *common.ChatID) ([]scoring.PlayoffMatch, error)
}

type playoffMatchDTO struct {
	Stage     string     `json:"stage"`
	Event     string     `json:"event"`
	First     string     `json:"first_team"`
	Second    string     `json:"second_team"`
	StartsAt  *time.Time `json:"starts_at,omitempty"`
	Predicted string     `json:"predicted,omitempty"`
	Actual    string     `json:"actual,omitempty"`
	Points    *int       `json:"points,omitempty"`
}

func playoffsHandler(deps MiniAppDeps) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		reader, ok := deps.Stats.(personalPlayoffsReader)
		if !ok {
			http.Error(w, "playoffs unavailable", http.StatusServiceUnavailable)
			return
		}
		selected, err := scopeFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		matches, err := reader.PersonalPlayoffs(r.Context(), user.ID, selected.Game, selected.ChatID)
		if err != nil {
			miniAppError(w, deps.Log, "playoffs unavailable", err)
			return
		}
		entries := make([]playoffMatchDTO, 0, len(matches))
		for _, match := range matches {
			dto := playoffMatchDTO{
				Stage: match.Stage, Event: match.Event, First: match.First, Second: match.Second,
				StartsAt: match.StartsAt, Points: match.Points,
			}
			if match.Predicted != nil {
				dto.Predicted = match.Predicted.String()
			}
			if match.Actual != nil {
				dto.Actual = match.Actual.String()
			}
			entries = append(entries, dto)
		}
		writeJSON(w, struct {
			Entries []playoffMatchDTO `json:"entries"`
		}{entries})
	})
}
