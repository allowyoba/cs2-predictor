package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type playoffTeamDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type finalPairDTO struct {
	Winner playoffTeamDTO `json:"winner"`
	Other  playoffTeamDTO `json:"other"`
}

type finalGradeDTO struct {
	Champion  bool `json:"champion"`
	Finalists int  `json:"finalists"`
}

type playoffPickDTO struct {
	Candidates []playoffTeamDTO `json:"candidates,omitempty"`
	ClosesAt   *time.Time       `json:"closes_at,omitempty"`
	Key        string           `json:"key,omitempty"`
	Closed     bool             `json:"closed"`
	Late       bool             `json:"late,omitempty"`
	Saved      *finalPairDTO    `json:"saved,omitempty"`
	Actual     *finalPairDTO    `json:"actual,omitempty"`
	Grade      *finalGradeDTO   `json:"grade,omitempty"`
}

func playoffPickView(f *scoring.FinalPrediction) *playoffPickDTO {
	if f == nil {
		return nil
	}
	out := &playoffPickDTO{Key: f.Key, Closed: f.Closed, Late: f.Late}
	team := func(t scoring.PlayoffTeam) playoffTeamDTO {
		return playoffTeamDTO{ID: t.ID.Value.String(), Name: t.Name}
	}
	pair := func(p scoring.FinalPair) *finalPairDTO {
		return &finalPairDTO{Winner: team(p.Winner), Other: team(p.Other)}
	}
	for _, candidate := range f.Candidates {
		out.Candidates = append(out.Candidates, team(candidate))
	}
	if !f.Deadline.IsZero() {
		out.ClosesAt = &f.Deadline
	}
	if f.Saved != nil {
		out.Saved = pair(f.Saved.FinalPair)
	}
	if f.Actual != nil {
		out.Actual = pair(*f.Actual)
	}
	if grade := f.Result(); grade != nil {
		out.Grade = &finalGradeDTO{Champion: grade.Champion, Finalists: grade.Finalists}
	}
	return out
}

func readPlayoffChoice(w http.ResponseWriter, r *http.Request) (scoring.PlayoffChoice, bool) {
	var data struct {
		Winner string `json:"winner"`
		Other  string `json:"other"`
		Key    string `json:"key"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&data) != nil || decoder.Decode(new(any)) != io.EOF || data.Key == "" || len(data.Key) > 64 {
		return scoring.PlayoffChoice{}, false
	}
	a, errA := uuid.Parse(data.Winner)
	b, errB := uuid.Parse(data.Other)
	if errA != nil || errB != nil || a == b || a == uuid.Nil || b == uuid.Nil {
		return scoring.PlayoffChoice{}, false
	}
	return scoring.PlayoffChoice{Winner: common.TeamID{Value: a}, Other: common.TeamID{Value: b}, Key: data.Key}, true
}

func playoffPickHandler(deps MiniAppDeps, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		store, ok := deps.Stats.(scoring.PlayoffWriter)
		if !ok {
			http.Error(w, "playoff picks unavailable", http.StatusServiceUnavailable)
			return
		}
		choice, ok := readPlayoffChoice(w, r)
		if !ok {
			http.Error(w, "invalid pick", http.StatusBadRequest)
			return
		}
		s, allowed, err := playoffScope(r, user.ID, authz, deps.Clock)
		if errors.Is(err, errPlayoffScope) || s.Event == (common.EventID{}) {
			http.Error(w, "invalid event", http.StatusBadRequest)
			return
		}
		if err != nil {
			miniAppError(w, deps.Log, "membership unavailable", err)
			return
		}
		if !allowed {
			http.Error(w, "group unavailable", http.StatusForbidden)
			return
		}
		err = store.SavePlayoffPick(r.Context(), s, choice)
		if errors.Is(err, scoring.ErrPlayoffChanged) {
			http.Error(w, "refresh playoff picks", http.StatusConflict)
			return
		}
		if err != nil {
			miniAppError(w, deps.Log, "playoff picks unavailable", err)
			return
		}
		writeJSON(w, map[string]bool{"saved": true})
	})
}
