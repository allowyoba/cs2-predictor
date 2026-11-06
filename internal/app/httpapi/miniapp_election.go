package httpapi

import (
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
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

func electionViewHandler(deps MiniAppDeps, active MiniAppActive) http.Handler {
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
		chats, err := active.UserChatStats(r.Context(), user.ID)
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
		year := deps.Clock.Now().Year()
		if raw := r.URL.Query().Get("year"); raw != "" {
			year, err = strconv.Atoi(raw)
			if err != nil || year < 2000 || year > deps.Clock.Now().Year() {
				http.Error(w, "invalid year", http.StatusBadRequest)
				return
			}
		}
		view, err := loadElectionView(r, deps, user.ID, common.ChatID{Value: chatID}, title, year)
		if err != nil {
			miniAppError(w, deps.Log, "election unavailable", err)
			return
		}
		writeJSON(w, view)
	})
}
func loadElectionView(r *http.Request, deps MiniAppDeps, userID common.UserID, chatID common.ChatID, title string, year int) (electionViewDTO, error) {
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
	b, err := deps.Elections.Find(r.Context(), chatID.Value, year, 2)
	if err != nil {
		return view, err
	}
	if b == nil {
		b, err = deps.Elections.Find(r.Context(), chatID.Value, year, 1)
	}
	if err != nil || b == nil {
		return view, err
	}
	return applyBallotView(view, *b, deps.Clock.Now()), nil
}
func applyBallotView(view electionViewDTO, b election.Ballot, now time.Time) electionViewDTO {
	view.Candidates = b.Candidates
	view.Counts = b.Counts
	view.WinnerID = b.WinnerID
	view.Stage = "prepared"
	if b.PollID != "" {
		view.Deadline = &b.Deadline
		view.PollURL = common.TelegramMessageURL(b.ChatID, &b.MessageID, b.TopicID)
		view.Stage = "voting"
		if b.Round == 2 {
			view.Stage = "runoff"
		}
	}
	if b.Closed || !b.Deadline.After(now) {
		view.Stage = "closing"
	}
	if b.Finished {
		view.Stage = "no_winner"
		if len(b.Candidates) < 3 && b.Round == 1 {
			view.Stage = "insufficient"
		}
		if b.WinnerID != nil {
			view.Stage = "winner"
		}
	}
	return view
}
