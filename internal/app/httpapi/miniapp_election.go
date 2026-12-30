package httpapi

import (
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"net/http"
	"strconv"
	"time"
)

type electionViewDTO struct {
	Year              int                  `json:"year"`
	Chat              string               `json:"chat"`
	Stage             string               `json:"stage"`
	Candidates        []election.Candidate `json:"candidates"`
	PredictionsNeeded int                  `json:"predictions_needed"`
	TournamentsNeeded int                  `json:"tournaments_needed"`
	Eligible          bool                 `json:"eligible"`
	Deadline          *time.Time           `json:"deadline,omitempty"`
	PollURL           string               `json:"poll_url,omitempty"`
	WinnerID          *int64               `json:"winner_id,omitempty"`
	Counts            []int                `json:"counts"`
}

func electionViewHandler(deps MiniAppDeps, active MiniAppActive, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if active == nil || deps.YearRanking == nil || deps.Elections == nil {
			http.Error(w, "election unavailable", http.StatusServiceUnavailable)
			return
		}
		chatID, err := strconv.ParseInt(r.URL.Query().Get("chat"), 10, 64)
		if err != nil || chatID >= 0 {
			http.Error(w, "invalid chat", http.StatusBadRequest)
			return
		}
		id := common.ChatID{Value: chatID}
		chats, err := active.UserChatStatsForPeriod(r.Context(), user.ID, scoring.AllTime().ForChat(&id))
		if err != nil {
			miniAppError(w, deps.Log, "chats unavailable", err)
			return
		}
		title := ""
		for _, chat := range chats {
			if chat.ChatID.Value == chatID {
				title = chat.ChatTitle
				break
			}
		}
		if title == "" {
			http.Error(w, "access denied", http.StatusForbidden)
			return
		}
		year, ok := electionYear(r.URL.Query().Get("year"), deps.Clock.Now().Year())
		if !ok {
			http.Error(w, "invalid year", http.StatusBadRequest)
			return
		}
		group, err := memberChat(r.Context(), user.ID, &id, authz)
		if err != nil {
			miniAppError(w, deps.Log, "membership check unavailable", err)
			return
		}
		if group == nil {
			http.Error(w, "access denied", http.StatusForbidden)
			return
		}
		view, err := loadElectionView(r, deps, user.ID, *group, title, year)
		if err != nil {
			miniAppError(w, deps.Log, "election unavailable", err)
			return
		}
		writeJSON(w, view)
	})
}

func electionYear(raw string, current int) (int, bool) {
	if raw == "" {
		return current, true
	}
	year, err := strconv.Atoi(raw)
	return year, err == nil && year >= 2000 && year <= current
}

func loadElectionView(r *http.Request, deps MiniAppDeps, userID common.UserID, chatID common.ChatID, title string, year int) (electionViewDTO, error) {
	now := deps.Clock.Now()
	b, err := election.SelectedBallot(r.Context(), deps.Elections, chatID.Value, year, now.Month() == time.January && r.URL.Query().Get("year") == "")
	if err != nil {
		return electionViewDTO{}, err
	}
	if b != nil {
		year = b.Year
	}
	view := electionViewDTO{Year: year, Chat: title, Stage: "qualifying", PredictionsNeeded: 50, TournamentsNeeded: 3, Candidates: []election.Candidate{}, Counts: []int{}}
	rows, err := deps.YearRanking.Leaderboard(r.Context(), chatID, scoring.ForYear(year))
	if err != nil {
		return view, err
	}
	for _, row := range rows {
		if row.UserID == userID {
			view.PredictionsNeeded = max(0, 50-row.Predictions)
			view.TournamentsNeeded = max(0, 3-row.Tournaments)
		}
	}
	view.Eligible = view.PredictionsNeeded == 0 && view.TournamentsNeeded == 0
	if b != nil {
		return applyBallotView(view, *b, now), nil
	}
	if switches, ok := deps.BotSettings.(common.NotifySwitchboard); ok {
		enabled, err := election.Enabled(r.Context(), switches, chatID.Value)
		if err != nil {
			return view, err
		}
		if !enabled {
			view.Stage = "disabled"
		}
	}
	view.Candidates = election.Ranking(rows, chatID.Value, year)
	if len(view.Candidates) > 10 {
		view.Candidates = view.Candidates[:10]
	}
	return view, nil
}

func applyBallotView(view electionViewDTO, b election.Ballot, now time.Time) electionViewDTO {
	view.Candidates = b.Candidates
	view.Counts = []int{}
	view.WinnerID, view.Deadline, view.PollURL = nil, nil, ""
	if b.Closed {
		view.Counts = b.Counts
		if b.Finished {
			view.WinnerID = b.WinnerID
		}
	}
	if b.PollID != "" {
		view.PollURL = common.TelegramMessageURL(b.ChatID, &b.MessageID, b.TopicID)
	}
	switch {
	case b.Finished && b.Round == 1 && len(b.Candidates) < 3:
		view.Stage = "insufficient"
	case view.WinnerID != nil:
		view.Stage = "winner"
	case b.Finished && (b.Closed || b.PollID == ""):
		view.Stage = "no_winner"
	case b.VotingOpen(now):
		view.Deadline = &b.Deadline
		view.Stage = "voting"
		if b.Round == 2 {
			view.Stage = "runoff"
		}
	case b.PollID != "" || b.Closed:
		view.Stage = "closing"
	default:
		view.Stage = "prepared"
	}
	return view
}
