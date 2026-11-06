package httpapi

import (
	"github.com/google/uuid"
	"net/http"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
)

func matchCardHandler(catalog competition.Catalog) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if catalog == nil {
			http.Error(w, "cards unavailable", http.StatusServiceUnavailable)
			return
		}
		parsed, parseErr := uuid.Parse(r.PathValue("id"))
		id := common.MatchID{Value: parsed}
		if parseErr != nil {
			http.NotFound(w, r)
			return
		}
		match, err := catalog.FindMatch(r.Context(), id)
		if err != nil {
			http.Error(w, "card unavailable", http.StatusInternalServerError)
			return
		}
		if match == nil || match.FirstTeam == nil || match.SecondTeam == nil {
			http.NotFound(w, r)
			return
		}
		event, err := catalog.FindEvent(r.Context(), match.EventID)
		if err != nil || event == nil {
			http.NotFound(w, r)
			return
		}
		data, err := matchcard.Render(event.Name, match.FirstTeam.Name, match.SecondTeam.Name, match.Format.Label())
		if err != nil {
			http.Error(w, "card unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write(data)
	})
}
