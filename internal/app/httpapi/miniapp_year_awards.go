package httpapi

import (
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/platform/common"
	"net/http"
	"slices"
)

func yearAwardsHandler(deps MiniAppDeps, authz MiniAppAuthorizer) http.Handler {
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
		ids := make([]common.ChatID, 0, len(awards))
		for _, award := range awards {
			if award.PollURL != "" {
				ids = append(ids, common.ChatID{Value: award.ChatID})
			}
		}
		allowed, _ := memberChats(r.Context(), user.ID, ids, authz)
		// The award stays personal even when its original chat is no longer reachable.
		awards = slices.Clone(awards)
		for i, award := range awards {
			if !allowed[common.ChatID{Value: award.ChatID}] {
				awards[i].PollURL = ""
			}
		}
		writeJSON(w, awards)
	})
}
