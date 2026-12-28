package httpapi

import (
	"context"
	"net/http"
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
	PredictionChats(context.Context, common.UserID, competition.GameCode, *common.ChatID, time.Time) ([]common.ChatID, error)
	PredictionsForChats(context.Context, common.UserID, competition.GameCode, []common.ChatID, time.Time) ([]scoring.ActivePrediction, []scoring.OpenPrediction, error)
	UserMedals(ctx context.Context, userID common.UserID) ([]scoring.EventMedal, error)
	UserPredictionChats(ctx context.Context, userID common.UserID) ([]scoring.UserChatStanding, error)
	UserChatStatsForPeriod(ctx context.Context, userID common.UserID, period scoring.StatsPeriod) ([]scoring.UserChatStanding, error)
}

type activeEntryDTO struct {
	Scoring   *pollScoringDTO        `json:"scoring,omitempty"`
	Consensus *scoring.PollConsensus `json:"consensus,omitempty"`
	scoring.PollPrices
	AIState    *common.AIState    `json:"ai_state,omitempty"`
	AI         *common.AIForecast `json:"ai,omitempty"`
	VotingOpen bool               `json:"voting_open"`
	PollClosed bool               `json:"poll_closed"`
	PollURL    string             `json:"poll_url,omitempty"`
	Game       string             `json:"game"`
	Event      string             `json:"event"`
	Chat       string             `json:"chat"`
	First      string             `json:"first_team"`
	Second     string             `json:"second_team"`
	Predicted  string             `json:"predicted"`
	StartsAt   *time.Time         `json:"starts_at,omitempty"`
	Status     string             `json:"status"`
	ClosesAt   time.Time          `json:"closes_at,omitzero"`
	// Stream is the broadcast to watch it on, absent when none is
	// published — which is most matches until shortly before they start.
	Stream string `json:"stream,omitempty"`
	// Live marks a match already under way: the poll is closed, the result
	// isn't in yet, and there is nothing left to do but watch.
	Live bool `json:"live"`
}

type activeDTO struct {
	Unanswered []openPredictionDTO `json:"unanswered,omitempty"`
	Count      int                 `json:"count"`
	Entries    []activeEntryDTO    `json:"entries"`
}

// chatStandingDTO is one chat's record and medal count.
type chatStandingDTO struct {
	Odds        *scoring.OddsReturn `json:"odds,omitempty"`
	ID          int64               `json:"id"`
	Chat        string              `json:"chat"`
	Predictions int                 `json:"predictions"`
	Accuracy    int                 `json:"accuracy"`
	Points      int                 `json:"points"`
	Tournaments int                 `json:"tournaments"`
	Gold        int                 `json:"gold"`
	Silver      int                 `json:"silver"`
	Bronze      int                 `json:"bronze"`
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
		rows, open, err := activeView(r.Context(), active, user.ID, selected, authz, deps.Clock)
		if err != nil {
			miniAppError(w, deps.Log, "active predictions unavailable", err)
			return
		}
		body := activeDTO{Entries: make([]activeEntryDTO, 0, len(rows)), Unanswered: open}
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
				deps.Log.Warn("AI status unavailable", miniAppErrorType(err))
			}
		}
		forecasts := activeForecasts(r.Context(), active, rows, deps)
		now := deps.Clock.Now()
		for _, row := range rows {
			state, hasState := states[row.PollID]
			var statePtr *common.AIState
			if hasState {
				statePtr = &state
			}
			body.Entries = append(body.Entries, activeEntry(row, now, statePtr, forecasts[row.PollID]))
		}
		body.Count = len(body.Entries)
		writeJSON(w, body)
	})
}

func activeEntry(row scoring.ActivePrediction, now time.Time, state *common.AIState, forecast *common.AIForecast) activeEntryDTO {
	closed := row.PollClosed && !row.VotingOpen
	if !closed {
		row.Consensus, forecast = nil, nil
	}
	var deadline time.Time
	if row.ScheduledAt != nil && row.ScheduledAt.Equal(row.ClosesAt) {
		deadline = row.ClosesAt
	} else {
		row.PollPrices = scoring.PollPrices{}
	}
	open := row.VotingOpen && !row.PollClosed && !row.Live && now.Before(deadline)
	if !open && !closed {
		row.PollMessageID = nil
	}
	return activeEntryDTO{
		Scoring: pollScoring(row.PointsMode, row.Format), Consensus: row.Consensus,
		AIState: state, AI: forecast, PollPrices: row.PollPrices,
		Game: string(row.Game), Event: row.EventName, Chat: row.ChatTitle,
		First: row.FirstTeamName, Second: row.SecondTeamName,
		Predicted: row.PredictedScore.String(), StartsAt: row.ScheduledAt,
		ClosesAt: deadline, Stream: row.StreamURL, Status: string(row.Status),
		VotingOpen: open, PollClosed: closed, Live: row.Live,
		PollURL: common.TelegramMessageURL(row.ChatID.Value, row.PollMessageID, row.PollTopicID),
	}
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
		standings, err := active.UserChatStatsForPeriod(r.Context(), user.ID, selected.period(scoring.AllTime()))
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
				Odds: scoring.VirtualReturn(standing.OddsProfit, standing.OddsStakes), ID: standing.ChatID.Value, Chat: standing.ChatTitle, Predictions: standing.Predictions,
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
		if row.PollClosed && !row.VotingOpen {
			ids = append(ids, row.PollID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	found, err := reader.AIForecasts(ctx, ids)
	if err != nil {
		if deps.Log != nil {
			deps.Log.Warn("active AI forecasts unavailable", miniAppErrorType(err))
		}
		return nil
	}
	return found
}
