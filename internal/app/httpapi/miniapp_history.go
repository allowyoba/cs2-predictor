package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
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

type pagedMiniAppBets interface {
	UserBetsPage(context.Context, common.UserID, *common.ChatID, competition.GameCode, string, int, *scoring.UserBetCursor) ([]scoring.UserBet, *scoring.UserBetCursor, error)
}

type dailyMiniAppBets interface {
	UserBetsDayPage(context.Context, common.UserID, *common.ChatID, competition.GameCode, string, int, *scoring.UserBetCursor, time.Time) ([]scoring.UserBet, *scoring.UserBetCursor, error)
}

// historyEntryDTO is one row as the app renders it.
type historyEntryDTO struct {
	SettlementPending bool             `json:"settlement_pending,omitempty"`
	Odds              *scoring.BetOdds `json:"odds,omitempty"`
	MixedScoring      bool             `json:"mixed_scoring,omitempty"`
	Scoring           *pollScoringDTO  `json:"scoring,omitempty"`
	matchID           common.MatchID
	Consensus         *scoring.PollConsensus `json:"consensus,omitempty"`
	PlayedAt          time.Time              `json:"played_at"`
	Game              string                 `json:"game"`
	Event             string                 `json:"event"`
	EventID           string                 `json:"event_id,omitempty"`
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
	Count      int               `json:"count"`
	NextCursor string            `json:"next_cursor,omitempty"`
	Entries    []historyEntryDTO `json:"entries"`
}

// miniappHistoryLimit bounds one response, for the same reason the team
// list is bounded: a screen shows a feed, not an archive.
const miniappHistoryLimit = 100

// historyHandler serves GET /api/miniapp/v1/me/history.
func historyHandler(deps MiniAppDeps, history MiniAppHistory, authz MiniAppAuthorizer) http.Handler {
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
		body, err := readHistory(r.Context(), history, user.ID, filter)
		if err != nil {
			if errors.Is(err, errInvalidHistoryCursor) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			miniAppError(w, deps.Log, "history unavailable", err)
			return
		}
		addHistoryConsensus(r.Context(), history, authz, user.ID, filter.scope.ChatID, body.Entries)
		writeJSON(w, body)
	})
}

func readHistory(ctx context.Context, history MiniAppHistory, userID common.UserID, filter historyFilter) (historyDTO, error) {
	repo, paged := history.(pagedMiniAppBets)
	if paged || !filter.day.IsZero() {
		var bets []scoring.UserBet
		var next *scoring.UserBetCursor
		var err error
		if !filter.day.IsZero() {
			daily, ok := history.(dailyMiniAppBets)
			if !ok {
				return historyDTO{}, errors.New("daily history unavailable")
			}
			bets, next, err = daily.UserBetsDayPage(ctx, userID, filter.scope.ChatID, filter.scope.Game, filter.result, filter.limit, filter.after, filter.day)
		} else {
			bets, next, err = repo.UserBetsPage(ctx, userID, filter.scope.ChatID, filter.scope.Game, filter.result, filter.limit, filter.after)
		}
		if err != nil {
			return historyDTO{}, err
		}
		body := buildHistory(bets, filter)
		if next != nil {
			data, err := json.Marshal(next)
			if err != nil {
				return historyDTO{}, err
			}
			body.NextCursor = base64.RawURLEncoding.EncodeToString(data)
		}
		return body, nil
	}
	if filter.after != nil {
		return historyDTO{}, errInvalidHistoryCursor
	}
	if repo, ok := history.(scopedMiniAppBets); ok {
		bets, err := repo.ScopedUserBets(ctx, userID, filter.scope.ChatID, filter.scope.Game, filter.result, scoring.UserBetsMaxRows)
		return buildHistory(bets, filter), err
	}
	bets, err := history.UserBets(ctx, userID, filter.scope.ChatID, scoring.UserBetsMaxRows)
	return buildHistory(bets, filter), err
}

func parseHistoryCursor(raw string) (*scoring.UserBetCursor, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 512 {
		return nil, errInvalidHistoryCursor
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	var cursor scoring.UserBetCursor
	if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.MatchID == (common.MatchID{}) ||
		cursor.PlayedAt.IsZero() || cursor.PredictedScore.First < 0 || cursor.PredictedScore.Second < 0 ||
		cursor.PredictedScore.First > math.MaxInt32 || cursor.PredictedScore.Second > math.MaxInt32 {
		return nil, errInvalidHistoryCursor
	}
	return &cursor, nil
}

// historyFilter is the scope every screen shares, plus the one narrowing
// that belongs to this screen alone: correct or wrong. The discipline and
// the chat are NOT read here — the page used to carry its own chips for
// them beside the app's filter bar, two controls for one question.
type historyFilter struct {
	scope  scope
	result string
	limit  int
	after  *scoring.UserBetCursor
	day    time.Time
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
	if raw := r.URL.Query().Get("day"); raw != "" {
		filter.day, err = time.Parse(time.DateOnly, raw)
		if err != nil || filter.day.IsZero() {
			return historyFilter{}, errors.New("invalid calendar date")
		}
	}
	filter.after, err = parseHistoryCursor(r.URL.Query().Get("cursor"))
	return filter, err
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
			body.Entries[at].Odds = nil
			body.Entries[at].SettlementPending = body.Entries[at].SettlementPending || bet.SettlementPending
			body.Entries[at].Points += bet.Points
			body.Entries[at].Recalculated = body.Entries[at].Recalculated || bet.Recalculated
			if rule := body.Entries[at].Scoring; rule != nil && rule.Mode != bet.PointsMode {
				body.Entries[at].Scoring = nil
				body.Entries[at].MixedScoring = bet.PointsMode.Valid()
			}
			if body.Entries[at].AwardKind != bet.AwardKind {
				body.Entries[at].AwardKind = ""
			}
			continue
		}
		if len(body.Entries) == filter.limit {
			continue
		}
		seen[key] = len(body.Entries)
		eventID := ""
		if bet.EventID != (common.EventID{}) {
			eventID = bet.EventID.Value.String()
		}
		body.Entries = append(body.Entries, historyEntryDTO{
			SettlementPending: bet.SettlementPending, Odds: bet.Odds, Scoring: pollScoring(bet.PointsMode, bet.Format),
			matchID: bet.MatchID, PlayedAt: bet.PlayedAt, Game: string(bet.Game), Event: bet.EventName, EventID: eventID, Tier: bet.EventTier, Chat: bet.ChatTitle,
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
	errInvalidResultFilter  = errors.New("invalid result filter")
	errInvalidHistoryCursor = errors.New("invalid history cursor")
	errInvalidLimit         = errors.New("invalid limit")
)

type historyConsensusReader interface {
	ClosedConsensus(context.Context, common.UserID, common.ChatID, []common.MatchID) (map[common.MatchID]*scoring.PollConsensus, error)
}

// A personal archive survives leaving a group. Its current vote totals do not.
func addHistoryConsensus(ctx context.Context, history MiniAppHistory, authz MiniAppAuthorizer, user common.UserID, group *common.ChatID, rows []historyEntryDTO) {
	reader, ok := history.(historyConsensusReader)
	if !ok || group == nil || group.Value >= 0 || len(rows) == 0 {
		return
	}
	allowed, err := memberChat(ctx, user, group, authz)
	if err != nil || allowed == nil {
		return
	}
	matches := make([]common.MatchID, 0, len(rows))
	for _, r := range rows {
		if r.Chats == 1 {
			matches = append(matches, r.matchID)
		}
	}
	values, err := reader.ClosedConsensus(ctx, user, *allowed, matches)
	if err != nil {
		return
	}
	for i, r := range rows {
		if r.Chats == 1 {
			rows[i].Consensus = values[r.matchID]
		}
	}
}
