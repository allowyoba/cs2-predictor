package httpapi

import (
	"context"
	"slices"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type openPredictionDTO struct {
	scoring.PollPrices
	Scoring  *pollScoringDTO `json:"scoring,omitempty"`
	Game     string          `json:"game"`
	Event    string          `json:"event"`
	Chat     string          `json:"chat"`
	Series   string          `json:"series"`
	First    string          `json:"first_team"`
	Second   string          `json:"second_team"`
	ClosesAt time.Time       `json:"closes_at"`
	PollURL  string          `json:"poll_url,omitempty"`
}

func activeView(ctx context.Context, active MiniAppActive, user common.UserID, selected scope, authz MiniAppAuthorizer, clock common.Clock) ([]scoring.ActivePrediction, []openPredictionDTO, error) {
	ids, err := active.PredictionChats(ctx, user, selected.Game, selected.ChatID, clock.Now())
	if err != nil {
		return nil, nil, err
	}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id common.ChatID) bool { return !selected.keepsChat(id) })
	allowed, err := memberChats(ctx, user, ids, authz)
	if err != nil {
		return nil, nil, err
	}
	groups := slices.DeleteFunc(ids, func(id common.ChatID) bool { return !allowed[id] })
	if len(groups) == 0 {
		return nil, nil, nil
	}

	// Chosen scores and deadlines can change while Telegram checks membership.
	rows, pending, err := active.PredictionsForChats(ctx, user, selected.Game, groups, clock.Now())
	if err != nil {
		return nil, nil, err
	}
	rows = slices.DeleteFunc(slices.Clone(rows), func(row scoring.ActivePrediction) bool { return !allowed[row.ChatID] || !selected.keepsActive(row) })
	return rows, openEntries(pending, selected, groups, clock.Now()), nil
}

func openEntries(polls []scoring.OpenPrediction, selected scope, groups []common.ChatID, now time.Time) []openPredictionDTO {
	entries := make([]openPredictionDTO, 0, len(polls))
	seen := make(map[common.ChatID]bool)
	for _, poll := range polls {
		if !now.Before(poll.ClosesAt) || !selected.keepsGame(poll.Game) || !slices.Contains(groups, poll.ChatID) {
			continue
		}
		if !seen[poll.ChatID] && len(seen) >= 8 {
			continue
		}
		seen[poll.ChatID] = true
		entries = append(entries, openPredictionDTO{
			Scoring:    pollScoring(poll.PointsMode, poll.Format),
			PollPrices: poll.PollPrices,
			Game:       string(poll.Game), Event: poll.Event, Chat: poll.ChatTitle, Series: poll.Format.Label(), First: poll.First, Second: poll.Second,
			ClosesAt: poll.ClosesAt, PollURL: common.TelegramMessageURL(poll.ChatID.Value, &poll.MessageID, poll.TopicID),
		})
	}
	return entries
}
