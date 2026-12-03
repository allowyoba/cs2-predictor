package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// The history screen: every settled prediction this person has made, newest
// first, across every chat they play in.
//
// The bot's own bets screen is scoped to one chat and can leave the
// tournament implicit. This one can't: a cross-chat list of team names
// with no discipline and no tournament reads as a pile of near-duplicates,
// which is why UserBet carries both.

// MiniAppHistory is the read behind it.
type MiniAppHistory interface {
	UserBets(ctx context.Context, userID common.UserID, chatID *common.ChatID, limit int) ([]scoring.UserBet, error)
}

type scopedMiniAppBets interface {
	ScopedUserBets(context.Context, common.UserID, *common.ChatID, competition.GameCode, string, int) ([]scoring.UserBet, error)
}

// historyEntryDTO is one row as the app renders it.
type historyEntryDTO struct {
	PlayedAt time.Time `json:"played_at"`
	Game     string    `json:"game"`
	Event    string    `json:"event"`
	// Tier is the tournament's own tier, so a Major and a qualifier don't
	// read as the same row.
	Tier         string `json:"tier,omitempty"`
	Chat         string `json:"chat"`
	First        string `json:"first_team"`
	Second       string `json:"second_team"`
	Predicted    string `json:"predicted"`
	Actual       string `json:"actual"`
	Correct      bool   `json:"correct"`
	Points       int    `json:"points"`
	AwardKind    string `json:"award_kind"`
	Recalculated bool   `json:"recalculated"`
	// Chats is how many chats this same prediction was made in. Somebody
	// in two groups following the same tournament predicts the same match
	// twice, and two identical rows in a feed read as a bug — so they
	// collapse into one row that says so.
	Chats int `json:"chats"`
}

type historyDTO struct {
	Count   int               `json:"count"`
	Entries []historyEntryDTO `json:"entries"`
}

// miniappHistoryLimit bounds one response, for the same reason the team
// list is bounded: a screen shows a feed, not an archive.
const miniappHistoryLimit = 100

// historyHandler serves GET /api/miniapp/v1/me/history.
func historyHandler(deps MiniAppDeps, history MiniAppHistory) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if history == nil {
			http.Error(w, "history is not configured", http.StatusServiceUnavailable)
			return
		}
		filter, err := parseHistoryFilter(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var bets []scoring.UserBet
		if repo, ok := history.(scopedMiniAppBets); ok {
			bets, err = repo.ScopedUserBets(r.Context(), user.ID, filter.scope.ChatID, filter.scope.Game, filter.result, scoring.UserBetsMaxRows)
		} else {
			bets, err = history.UserBets(r.Context(), user.ID, filter.scope.ChatID, scoring.UserBetsMaxRows)
		}
		if err != nil {
			miniAppError(w, deps.Log, "history unavailable", err)
			return
		}
		writeJSON(w, buildHistory(bets, filter))
	})
}

// historyFilter is the scope every screen shares, plus the one narrowing
// that belongs to this screen alone: correct or wrong. The discipline and
// the chat are NOT read here — the page used to carry its own chips for
// them beside the app's filter bar, two controls for one question.
type historyFilter struct {
	scope  scope
	result string
	limit  int
}

func parseHistoryFilter(r *http.Request) (historyFilter, error) {
	selected, err := scopeFrom(r)
	if err != nil {
		return historyFilter{}, err
	}
	filter := historyFilter{
		scope:  selected,
		result: strings.ToLower(strings.TrimSpace(r.URL.Query().Get("result"))),
		limit:  miniappHistoryLimit,
	}
	if filter.result != "" && filter.result != "correct" && filter.result != "wrong" {
		// Refused rather than ignored: a screen showing everything while a
		// chip claims otherwise is worse than an error.
		return historyFilter{}, errInvalidResultFilter
	}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return historyFilter{}, errInvalidLimit
		}
		filter.limit = min(parsed, miniappHistoryLimit)
	}
	return filter, nil
}

type historyPredictionKey struct {
	match                common.MatchID
	prediction, result   competition.MatchScore
	playedAt             time.Time
	game                 competition.GameCode
	event, first, second string
}

func historyKey(bet scoring.UserBet) historyPredictionKey {
	key := historyPredictionKey{match: bet.MatchID, prediction: bet.PredictedScore, result: bet.ActualScore}
	if bet.MatchID == (common.MatchID{}) {
		key.playedAt, key.game, key.event = bet.PlayedAt.UTC(), bet.Game, bet.EventName
		key.first, key.second = bet.FirstTeamName, bet.SecondTeamName
	}
	return key
}

// buildHistory renders the filtered bets and collapses identical predictions across chats.
func buildHistory(bets []scoring.UserBet, filter historyFilter) historyDTO {
	body := historyDTO{Entries: make([]historyEntryDTO, 0, min(filter.limit, len(bets)))}
	// The same match predicted in two chats is one prediction as far as
	// this feed is concerned: identical teams, identical call, identical
	// result. Merged, with the points added up and the count kept, rather
	// than shown twice as if the person had predicted twice.
	seen := map[historyPredictionKey]int{}
	for _, bet := range bets {
		if !filter.matches(bet) {
			continue
		}
		key := historyKey(bet)
		if at, ok := seen[key]; ok {
			body.Entries[at].Chats++
			body.Entries[at].Points += bet.Points
			body.Entries[at].Recalculated = body.Entries[at].Recalculated || bet.Recalculated
			if body.Entries[at].AwardKind != bet.AwardKind {
				body.Entries[at].AwardKind = ""
			}
			continue
		}
		if len(body.Entries) == filter.limit {
			continue
		}
		seen[key] = len(body.Entries)
		body.Entries = append(body.Entries, historyEntryDTO{
			PlayedAt: bet.PlayedAt, Game: string(bet.Game), Event: bet.EventName, Tier: bet.EventTier, Chat: bet.ChatTitle,
			First: bet.FirstTeamName, Second: bet.SecondTeamName,
			Predicted: bet.PredictedScore.String(), Actual: bet.ActualScore.String(),
			Correct: bet.Correct, Points: bet.Points, Chats: 1, AwardKind: bet.AwardKind, Recalculated: bet.Recalculated,
		})
	}
	body.Count = len(body.Entries)
	return body
}

func (f historyFilter) matches(bet scoring.UserBet) bool {
	if !f.scope.keepsBet(bet) {
		return false
	}
	switch f.result {
	case "correct":
		return bet.Correct
	case "wrong":
		return !bet.Correct
	default:
		return true
	}
}

var (
	errInvalidResultFilter = errors.New("invalid result filter")
	errInvalidLimit        = errors.New("invalid limit")
)
