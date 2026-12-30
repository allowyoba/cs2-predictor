package httpapi

import (
	"net/http"
	"slices"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
)

func comparisonHandler(deps MiniAppDeps, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		selected, err := scopeFrom(r)
		period, periodErr := periodFrom(r)
		if err != nil || periodErr != nil || selected.ChatID == nil || selected.ChatID.Value >= 0 ||
			(selected.Game != "" && !slices.Contains(competition.Games, selected.Game)) {
			http.Error(w, "invalid comparison scope", http.StatusBadRequest)
			return
		}
		allowed, err := memberChat(r.Context(), user.ID, selected.ChatID, authz)
		if err != nil {
			miniAppError(w, deps.Log, "membership unavailable", err)
			return
		}
		if allowed == nil {
			writeJSON(w, scoring.ComparisonReport{Groups: []scoring.ComparisonGroup{}})
			return
		}
		reader, ok := deps.Stats.(scoring.ComparisonReader)
		if !ok {
			http.Error(w, "comparison unavailable", http.StatusServiceUnavailable)
			return
		}
		report, err := reader.CompareForecasts(r.Context(), user.ID, selected.period(period))
		if err != nil {
			miniAppError(w, deps.Log, "comparison unavailable", err)
			return
		}
		writeJSON(w, report)
	})
}
