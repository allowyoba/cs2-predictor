package election

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

var ErrNotSent = errors.New("election poll not sent")

const Kind = "player_of_year"

type Candidate struct {
	UserID      int64   `json:"user_id"`
	Name        string  `json:"name"`
	Points      int     `json:"points"`
	Predictions int     `json:"predictions"`
	Correct     int     `json:"correct"`
	Exact       int     `json:"exact"`
	Tournaments int     `json:"tournaments"`
	Podiums     int     `json:"podiums"`
	Score       float64 `json:"score"`
}

type Ballot struct {
	ChatID     int64       `json:"chatId"`
	Year       int         `json:"year"`
	Round      int         `json:"round"`
	Candidates []Candidate `json:"candidates"`
	PollID     string      `json:"poll_id"`
	MessageID  int64       `json:"message_id"`
	Deadline   time.Time   `json:"deadline"`
	Closed     bool        `json:"closed"`
	Counts     []int       `json:"counts"`
	Finished   bool        `json:"finished"`
	WinnerID   *int64      `json:"winner_id,omitempty"`
	TopicID    *int64      `json:"topic_id,omitempty"`
}

func (b Ballot) HasFinalists() bool {
	return b.Round == 2 || (b.Round == 1 && len(b.Candidates) >= 3)
}

func (b Ballot) VotingOpen(now time.Time) bool {
	return b.PollID != "" && !b.Closed && !b.Finished && b.Deadline.After(now)
}

type Award struct {
	PollURL   string `json:"poll_url,omitempty"`
	Votes     int    `json:"votes"`
	Year      int    `json:"year"`
	ChatID    int64  `json:"chat_id"`
	ChatTitle string `json:"chat_title"`
}

type Store interface {
	Find(context.Context, int64, int, int) (*Ballot, error)
	Pending(context.Context) ([]Ballot, error)
	Create(context.Context, Ballot) (bool, error)
	ClaimSend(context.Context, Ballot) (string, error)
	ReleaseSend(context.Context, Ballot, string) error
	Sent(context.Context, Ballot, string) error
	FindByPollID(context.Context, string) (*Ballot, error)
	CloseBallot(context.Context, string, []int) (bool, error)
	Finish(context.Context, Ballot) (bool, error)
	Awards(context.Context, int64) ([]Award, error)
}

// January elections are held for the previous year. An explicit year always wins.
func SelectedBallot(ctx context.Context, store Store, chatID int64, year int, januaryDefault bool) (*Ballot, error) {
	if store == nil {
		return nil, nil
	}
	latest := func(y int) (*Ballot, error) {
		b, err := store.Find(ctx, chatID, y, 2)
		if err != nil || b != nil {
			return b, err
		}
		return store.Find(ctx, chatID, y, 1)
	}
	if januaryDefault {
		b, err := latest(year - 1)
		if err != nil || (b != nil && (!b.Finished || b.PollID != "")) {
			return b, err
		}
	}
	return latest(year)
}

// Ranking compares qualified players on percentile ranks; a 20-prediction prior
// keeps a small sample near the chat's average rather than at either extreme.
func Ranking(rows []scoring.UserStanding, chatID int64, year int) []Candidate {
	var out []Candidate
	var predictions, correct, exact int
	for _, r := range rows {
		predictions += r.Predictions
		correct += r.CorrectPredictions
		exact += r.ExactPredictions
	}
	if predictions == 0 {
		return out
	}
	for _, r := range rows {
		if r.Predictions < 50 || r.Tournaments < 3 {
			continue
		}
		out = append(out, Candidate{UserID: r.UserID.Value, Name: r.DisplayName, Points: r.Points, Predictions: r.Predictions, Correct: r.CorrectPredictions, Exact: r.ExactPredictions, Tournaments: r.Tournaments, Podiums: r.GoldMedals + r.SilverMedals + r.BronzeMedals})
	}
	metrics := []func(Candidate) float64{
		func(c Candidate) float64 { return float64(c.Points) },
		func(c Candidate) float64 {
			return (float64(c.Correct) + 20*float64(correct)/float64(predictions)) / float64(c.Predictions+20)
		},
		func(c Candidate) float64 {
			return (float64(c.Exact) + 20*float64(exact)/float64(predictions)) / float64(c.Predictions+20)
		},
		func(c Candidate) float64 { return float64(c.Podiums) / float64(c.Tournaments) },
	}
	weights := []float64{35, 30, 20, 15}
	for i := range out {
		for k, metric := range metrics {
			less, equal := 0, 0
			for j := range out {
				if metric(out[j]) < metric(out[i]) {
					less++
				} else if metric(out[j]) == metric(out[i]) {
					equal++
				}
			}
			percentile := 0.5
			if len(out) > 1 {
				percentile = (float64(less) + float64(equal-1)/2) / float64(len(out)-1)
			}
			out[i].Score += weights[k] * percentile
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Points != b.Points {
			return a.Points > b.Points
		}
		if a.Exact != b.Exact {
			return a.Exact > b.Exact
		}
		return lottery(chatID, year, a.UserID) < lottery(chatID, year, b.UserID)
	})
	return out
}
func lottery(chat int64, year int, user int64) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%d:%d:%d", chat, year, user)))
}

func Leaders(b Ballot) []Candidate {
	var leaders []Candidate
	maxVotes := 0
	for i, c := range b.Candidates {
		if i >= len(b.Counts) {
			continue
		}
		votes := b.Counts[i]
		if votes > maxVotes {
			maxVotes = votes
			leaders = nil
		}
		if votes == maxVotes && votes > 0 {
			leaders = append(leaders, c)
		}
	}
	return leaders
}

func Enabled(ctx context.Context, switches common.NotifySwitchboard, chatID int64) (bool, error) {
	if switches == nil {
		return false, nil
	}
	prefs, err := switches.NotifySettings(ctx, common.ScopeChat, chatID)
	if err != nil {
		return false, err
	}
	on, exists := prefs[Kind]
	return !exists || on, nil
}
