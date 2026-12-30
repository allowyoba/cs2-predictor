package httpapi

import (
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
	"net/http"
	"slices"
)

func yearAwardsHandler(deps MiniAppDeps, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		selected, err := scopeFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if deps.Elections == nil {
			writeJSON(w, []election.Award{})
			return
		}
		awards, err := deps.Elections.Awards(r.Context(), user.ID.Value)
		if err != nil {
			miniAppError(w, deps.Log, "awards unavailable", err)
			return
		}
		// Annual elections span all games in a single group.
		awards = slices.DeleteFunc(slices.Clone(awards), func(award election.Award) bool {
			return !selected.keepsChat(common.ChatID{Value: award.ChatID})
		})
		ids := make([]common.ChatID, 0, len(awards))
		for _, award := range awards {
			if award.PollURL != "" {
				ids = append(ids, common.ChatID{Value: award.ChatID})
			}
		}
		allowed, _ := memberChats(r.Context(), user.ID, ids, authz)
		// The award stays personal even when its original chat is no longer reachable.
		for i, award := range awards {
			if !allowed[common.ChatID{Value: award.ChatID}] {
				awards[i].PollURL = ""
			}
		}
		writeJSON(w, awards)
	})
}
