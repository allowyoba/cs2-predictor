package httpapi

import (
	"context"
	"slices"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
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

type openPredictionReader interface {
	OpenPredictionGroups(context.Context, common.UserID, competition.GameCode, *common.ChatID, time.Time) ([]common.ChatID, error)
	OpenPredictions(context.Context, common.UserID, competition.GameCode, []common.ChatID, time.Time) ([]scoring.OpenPrediction, error)
}

func activeView(ctx context.Context, active MiniAppActive, user common.UserID, selected scope, authz MiniAppAuthorizer, clock common.Clock) ([]scoring.ActivePrediction, []openPredictionDTO, error) {
	rows, err := readActivePredictions(ctx, active, user, selected)
	if err != nil {
		return nil, nil, err
	}
	reader, ok := active.(openPredictionReader)
	var groups []common.ChatID
	if ok {
		groups, err = reader.OpenPredictionGroups(ctx, user, selected.Game, selected.ChatID, clock.Now())
		if err != nil {
			return nil, nil, err
		}
	}
	ids := slices.Clone(groups)
	for _, row := range rows {
		ids = append(ids, row.ChatID)
	}
	allowed, err := memberChats(ctx, user, ids, authz)
	if err != nil {
		return nil, nil, err
	}
	rows = slices.DeleteFunc(slices.Clone(rows), func(row scoring.ActivePrediction) bool { return !allowed[row.ChatID] || !selected.keepsActive(row) })
	groups = slices.DeleteFunc(slices.Clone(groups), func(id common.ChatID) bool { return !allowed[id] || !selected.keepsChat(id) })
	if len(groups) == 0 {
		return rows, nil, nil
	}
	pending, err := reader.OpenPredictions(ctx, user, selected.Game, groups, clock.Now())
	if err != nil {
		return nil, nil, err
	}
	return rows, openEntries(pending, selected, groups, clock.Now()), nil
}

func openEntries(polls []scoring.OpenPrediction, selected scope, groups []common.ChatID, now time.Time) []openPredictionDTO {
	entries := make([]openPredictionDTO, 0, len(polls))
	for _, poll := range polls {
		if !now.Before(poll.ClosesAt) || !selected.keepsGame(poll.Game) || !slices.Contains(groups, poll.ChatID) {
			continue
		}
		entries = append(entries, openPredictionDTO{
			Scoring:    pollScoring(poll.PointsMode, poll.Format),
			PollPrices: poll.PollPrices,
			Game:       string(poll.Game), Event: poll.Event, Chat: poll.ChatTitle, Series: poll.Format.Label(), First: poll.First, Second: poll.Second,
			ClosesAt: poll.ClosesAt, PollURL: common.TelegramMessageURL(poll.ChatID.Value, &poll.MessageID, poll.TopicID),
		})
	}
	return entries
}
