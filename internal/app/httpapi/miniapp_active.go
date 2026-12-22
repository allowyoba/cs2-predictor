package httpapi

import (
	"context"
	"net/http"
	"slices"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// Two reads that aren't about the past.
//
// Everything else the app shows is settled history. These are the parts
// somebody opens the app for on a match day — what they have riding right
// now — and the record of what they have won, which belongs to a chat
// rather than to a person in the abstract: finishing first among four
// friends and first among forty are different achievements, and merging
// them into one number tells you neither.

// MiniAppActive is the read behind both.
type MiniAppActive interface {
	ActivePredictions(ctx context.Context, userID common.UserID, limit int) ([]scoring.ActivePrediction, error)
	UserMedals(ctx context.Context, userID common.UserID) ([]scoring.EventMedal, error)
	UserChatStats(ctx context.Context, userID common.UserID) ([]scoring.UserChatStanding, error)
}

type activeEntryDTO struct {
	MarketPrices string             `json:"market_prices,omitempty"`
	ModelPrices  string             `json:"model_prices,omitempty"`
	AIState      *common.AIState    `json:"ai_state,omitempty"`
	AI           *common.AIForecast `json:"ai,omitempty"`
	VotingOpen   bool               `json:"voting_open"`
	PollURL      string             `json:"poll_url,omitempty"`
	Game         string             `json:"game"`
	Event        string             `json:"event"`
	Chat         string             `json:"chat"`
	First        string             `json:"first_team"`
	Second       string             `json:"second_team"`
	Predicted    string             `json:"predicted"`
	StartsAt     *time.Time         `json:"starts_at,omitempty"`
	Status       string             `json:"status"`
	ClosesAt     time.Time          `json:"closes_at"`
	// Stream is the broadcast to watch it on, absent when none is
	// published — which is most matches until shortly before they start.
	Stream string `json:"stream,omitempty"`
	// Live marks a match already under way: the poll is closed, the result
	// isn't in yet, and there is nothing left to do but watch.
	Live bool `json:"live"`
}

type activeDTO struct {
	Count   int              `json:"count"`
	Entries []activeEntryDTO `json:"entries"`
}

// chatStandingDTO is one chat's record and medal count.
type chatStandingDTO struct {
	ID          int64  `json:"id"`
	Chat        string `json:"chat"`
	Predictions int    `json:"predictions"`
	Accuracy    int    `json:"accuracy"`
	Points      int    `json:"points"`
	Tournaments int    `json:"tournaments"`
	Gold        int    `json:"gold"`
	Silver      int    `json:"silver"`
	Bronze      int    `json:"bronze"`
}

// medalDTO is one medal, said out loud: which place, in which tournament,
// in which chat, and when. A trophy shelf of unlabelled discs is a number
// with decoration on it.
type medalDTO struct {
	Place     int       `json:"place"`
	Event     string    `json:"event"`
	Chat      string    `json:"chat"`
	Game      string    `json:"game"`
	AwardedAt time.Time `json:"awarded_at"`
}

type chatsDTO struct {
	Count  int               `json:"count"`
	Chats  []chatStandingDTO `json:"chats"`
	Medals []medalDTO        `json:"medals"`
}

// activeHandler serves GET /api/miniapp/v1/me/active.
func activeHandler(deps MiniAppDeps, active MiniAppActive, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if active == nil {
			http.Error(w, "active predictions are not configured", http.StatusServiceUnavailable)
			return
		}
		selected, err := scopeFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rows, err := readActivePredictions(r.Context(), active, user.ID, selected)
		if err != nil {
			miniAppError(w, deps.Log, "active predictions unavailable", err)
			return
		}
		rows, err = accessiblePredictions(r.Context(), user.ID, rows, authz)
		if err != nil {
			miniAppError(w, deps.Log, "membership check unavailable", err)
			return
		}
		body := activeDTO{Entries: make([]activeEntryDTO, 0, len(rows))}
		if len(rows) == 0 {
			writeJSON(w, body)
			return
		}
		states := map[common.PollID]common.AIState{}
		if reader, ok := active.(interface {
			AIStates(context.Context, common.UserID, []common.PollID) (map[common.PollID]common.AIState, error)
		}); ok {
			ids := make([]common.PollID, len(rows))
			for i, row := range rows {
				ids[i] = row.PollID
			}
			var err error
			states, err = reader.AIStates(r.Context(), user.ID, ids)
			if err != nil && deps.Log != nil {
				deps.Log.Warn("AI status unavailable", "error", err)
			}
		}
		forecasts := activeForecasts(r.Context(), active, rows, deps)
		for _, row := range rows {
			state, hasState := states[row.PollID]
			var statePtr *common.AIState
			if hasState {
				statePtr = &state
			}
			body.Entries = append(body.Entries, activeEntryDTO{AIState: statePtr, MarketPrices: row.MarketPrices, ModelPrices: row.ModelPrices,
				AI: forecasts[row.PollID], Game: string(row.Game), Event: row.EventName, Chat: row.ChatTitle,
				First: row.FirstTeamName, Second: row.SecondTeamName,
				Predicted: row.PredictedScore.String(), StartsAt: row.ScheduledAt,
				ClosesAt: row.ClosesAt, Stream: row.StreamURL, Status: string(row.Status),
				VotingOpen: row.VotingOpen,
				PollURL:    common.TelegramMessageURL(row.ChatID.Value, row.PollMessageID, row.PollTopicID),
				Live:       row.Live,
			})
		}
		body.Count = len(body.Entries)
		writeJSON(w, body)
	})
}

func accessiblePredictions(ctx context.Context, user common.UserID, rows []scoring.ActivePrediction, authz MiniAppAuthorizer) ([]scoring.ActivePrediction, error) {
	ids := make([]common.ChatID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ChatID)
	}
	allowed, err := memberChats(ctx, user, ids, authz)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row scoring.ActivePrediction) bool { return !allowed[row.ChatID] }), nil
}

func readActivePredictions(ctx context.Context, active MiniAppActive, userID common.UserID, selected scope) ([]scoring.ActivePrediction, error) {
	if reader, ok := active.(interface {
		ScopedActivePredictions(context.Context, common.UserID, competition.GameCode, *common.ChatID, int) ([]scoring.ActivePrediction, error)
	}); ok {
		return reader.ScopedActivePredictions(ctx, userID, selected.Game, selected.ChatID, scoring.ActivePredictionsMax)
	}
	rows, err := active.ActivePredictions(ctx, userID, scoring.ActivePredictionsMax)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row scoring.ActivePrediction) bool {
		return !selected.keepsActive(row)
	}), nil
}

// chatsHandler serves GET /api/miniapp/v1/me/chats: the per-chat record,
// with the medals that were awarded there.
func chatsHandler(deps MiniAppDeps, active MiniAppActive) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if active == nil {
			http.Error(w, "chat statistics are not configured", http.StatusServiceUnavailable)
			return
		}
		selected, err := scopeFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		standings, err := active.UserChatStats(r.Context(), user.ID)
		if err != nil {
			miniAppError(w, deps.Log, "chat statistics unavailable", err)
			return
		}
		medals, err := active.UserMedals(r.Context(), user.ID)
		if err != nil {
			miniAppError(w, deps.Log, "medals unavailable", err)
			return
		}

		// Counted from the medals themselves rather than read from a
		// second query, so the tally above a chat and the list below it
		// can never disagree — and both obey the discipline filter.
		body := chatsDTO{
			Chats:  make([]chatStandingDTO, 0, len(standings)),
			Medals: make([]medalDTO, 0, len(medals)),
		}
		byChat := map[common.ChatID]*scoring.MedalCount{}
		for _, medal := range medals {
			if !selected.keepsMedal(medal) {
				continue
			}
			count, ok := byChat[medal.ChatID]
			if !ok {
				count = &scoring.MedalCount{}
				byChat[medal.ChatID] = count
			}
			switch medal.Place {
			case 1:
				count.Gold++
			case 2:
				count.Silver++
			case 3:
				count.Bronze++
			}
			body.Medals = append(body.Medals, medalDTO{
				Place: medal.Place, Event: medal.EventName, Chat: medal.ChatTitle,
				Game: string(medal.Game), AwardedAt: medal.AwardedAt,
			})
		}

		for _, standing := range standings {
			if !selected.keepsChat(standing.ChatID) {
				continue
			}
			var medal scoring.MedalCount
			if count, ok := byChat[standing.ChatID]; ok {
				medal = *count
			}
			body.Chats = append(body.Chats, chatStandingDTO{
				ID: standing.ChatID.Value, Chat: standing.ChatTitle, Predictions: standing.Predictions,
				Accuracy: standing.AccuracyPercent(), Points: standing.Points,
				Tournaments: standing.Tournaments,
				Gold:        medal.Gold, Silver: medal.Silver, Bronze: medal.Bronze,
			})
		}
		body.Count = len(body.Chats)
		writeJSON(w, body)
	})
}

func activeForecasts(ctx context.Context, active MiniAppActive, rows []scoring.ActivePrediction, deps MiniAppDeps) map[common.PollID]*common.AIForecast {
	reader, ok := active.(interface {
		AIForecasts(context.Context, []common.PollID) (map[common.PollID]*common.AIForecast, error)
	})
	if !ok {
		return nil
	}
	ids := make([]common.PollID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.PollID)
	}
	found, err := reader.AIForecasts(ctx, ids)
	if err != nil && deps.Log != nil {
		deps.Log.Warn("active AI forecasts unavailable", "error", err)
	}
	return found
}
