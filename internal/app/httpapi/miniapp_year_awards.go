package httpapi

import (
	"cs2predictor/internal/domain/election"
	"net/http"
)

func yearAwardsHandler(deps MiniAppDeps) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if deps.Elections == nil {
			writeJSON(w, []election.Award{})
			return
		}
		awards, err := deps.Elections.Awards(r.Context(), user.ID.Value)
		if err != nil {
			miniAppError(w, deps.Log, "awards unavailable", err)
			return
		}
		writeJSON(w, awards)
	})
}
