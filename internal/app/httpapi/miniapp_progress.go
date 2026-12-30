package httpapi

import (
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"net/http"
	"slices"
)

func progressHandler(deps MiniAppDeps, active MiniAppActive, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		reader, ok := active.(scoring.PlayerProgressReader)
		if !ok {
			http.Error(w, "progress unavailable", http.StatusServiceUnavailable)
			return
		}
		selected, err := scopeFrom(r)
		if err != nil || (selected.Game != "" && !slices.Contains(competition.Games, selected.Game)) {
			http.Error(w, "invalid scope", http.StatusBadRequest)
			return
		}
		if selected.ChatID != nil {
			allowed, err := memberChat(r.Context(), user.ID, selected.ChatID, authz)
			if err != nil {
				miniAppError(w, deps.Log, "membership unavailable", err)
				return
			}
			if allowed == nil {
				writeJSON(w, scoring.PlayerProgress{Days: []scoring.ProgressDay{}})
				return
			}
		}
		report, err := reader.PlayerProgress(r.Context(), selected.ChatID, user.ID, selected.Game, deps.Clock.Now())
		if err != nil {
			miniAppError(w, deps.Log, "progress unavailable", err)
			return
		}
		writeJSON(w, report)
	})
}
