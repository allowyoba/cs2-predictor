package httpapi

import (
	"errors"
	"net/http"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type playoffMatchDTO struct {
	Stage     string     `json:"stage"`
	Round     string     `json:"round,omitempty"`
	Slot      int        `json:"slot,omitempty"`
	Series    string     `json:"series,omitempty"`
	Event     string     `json:"event"`
	First     string     `json:"first_team"`
	Second    string     `json:"second_team"`
	StartsAt  *time.Time `json:"starts_at,omitempty"`
	Predicted string     `json:"predicted,omitempty"`
	Actual    string     `json:"actual,omitempty"`
	Points    *int       `json:"points,omitempty"`
	PollURL   string     `json:"poll_url,omitempty"`
	ClosesAt  *time.Time `json:"closes_at,omitempty"`
	Corrected bool       `json:"corrected,omitempty"`
}

type playoffEventDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Game string `json:"game"`
}

type playoffDTO struct {
	Final    *playoffPickDTO   `json:"final,omitempty"`
	Events   []playoffEventDTO `json:"events"`
	Selected string            `json:"selected,omitempty"`
	Entries  []playoffMatchDTO `json:"entries"`
}

var errPlayoffScope = errors.New("invalid playoff scope")

func playoffScope(r *http.Request, user common.UserID, authz MiniAppAuthorizer, clock common.Clock) (scoring.PlayoffScope, bool, error) {
	selected, err := scopeFrom(r)
	if err != nil {
		return scoring.PlayoffScope{}, false, errPlayoffScope
	}
	s := scoring.PlayoffScope{User: user, Game: selected.Game, Chat: selected.ChatID}
	if raw := r.URL.Query().Get("event"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			return s, false, errPlayoffScope
		}
		s.Event = common.EventID{Value: id}
	}
	if selected.ChatID != nil {
		allowed, err := memberChat(r.Context(), user, selected.ChatID, authz)
		if err != nil || allowed == nil {
			return s, false, err
		}
	}
	s.Now = clock.Now()
	return s, true, nil
}

func playoffsHandler(deps MiniAppDeps, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		reader, ok := deps.Stats.(scoring.PlayoffReader)
		if !ok {
			http.Error(w, "playoffs unavailable", http.StatusServiceUnavailable)
			return
		}
		s, allowed, err := playoffScope(r, user.ID, authz, deps.Clock)
		if errors.Is(err, errPlayoffScope) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			miniAppError(w, deps.Log, "membership unavailable", err)
			return
		}
		if !allowed {
			writeJSON(w, playoffView(scoring.PlayoffBoard{}))
			return
		}
		board, err := reader.PlayoffBoard(r.Context(), s)
		if err != nil {
			miniAppError(w, deps.Log, "playoffs unavailable", err)
			return
		}
		writeJSON(w, playoffView(board))
	})
}

func playoffView(board scoring.PlayoffBoard) playoffDTO {
	out := playoffDTO{Final: playoffPickView(board.Final), Events: []playoffEventDTO{}, Entries: []playoffMatchDTO{}}
	if board.Selected != (common.EventID{}) {
		out.Selected = board.Selected.Value.String()
	}
	for _, e := range board.Events {
		out.Events = append(out.Events, playoffEventDTO{ID: e.ID.Value.String(), Name: e.Name, Game: string(e.Game)})
	}
	for _, m := range board.Matches {
		dto := playoffMatchDTO{Stage: m.Stage, Round: m.Round.Code, Slot: m.Round.Slot, Series: m.Format.Label(), Event: m.Event, First: m.First, Second: m.Second, StartsAt: m.StartsAt, Points: m.Points, PollURL: m.PollURL, ClosesAt: m.ClosesAt, Corrected: m.Corrected}
		if m.Predicted != nil {
			dto.Predicted = m.Predicted.String()
		}
		if m.Actual != nil {
			dto.Actual = m.Actual.String()
		}
		out.Entries = append(out.Entries, dto)
	}
	return out
}
