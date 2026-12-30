package scoring

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

var ErrPlayoffChanged = errors.New("playoff choices changed")

type PlayoffWriter interface {
	SavePlayoffPick(context.Context, PlayoffScope, PlayoffChoice) error
}

type PlayoffTeam struct {
	ID   common.TeamID
	Name string
}

type FinalPair struct {
	Winner, Other PlayoffTeam
}

type PlayoffChoice struct {
	Winner, Other common.TeamID
	Key           string
}

type SavedFinal struct {
	FinalPair
	PickedAt, Deadline time.Time
	Revision           int
}

type FinalPrediction struct {
	Candidates []PlayoffTeam
	Deadline   time.Time
	Key        string
	Saved      *SavedFinal
	Actual     *FinalPair
	Late       bool
	Closed     bool
}

type KnockoutMatch struct {
	Code               string
	Status             competition.MatchStatus
	Scheduled, Started *time.Time
	First, Second      PlayoffTeam
	Result             *competition.MatchScore
}

// Form the field only from confirmed playoff entrants. Upper and lower finals
// do not identify the tournament winner.
func TournamentFinal(id common.EventID, matches []KnockoutMatch, saved *SavedFinal, now time.Time, active bool) FinalPrediction {
	f := FinalPrediction{Saved: saved, Closed: !active}
	field := f.observeField(matches)
	hasSchedule := !f.Deadline.IsZero()
	if saved != nil {
		f.Late = !f.Deadline.IsZero() && !saved.PickedAt.Before(f.Deadline)
		if f.Deadline.IsZero() || saved.Deadline.Before(f.Deadline) {
			f.Deadline = saved.Deadline
		}
	}
	if !f.Deadline.IsZero() && !now.Before(f.Deadline) {
		f.Closed = true
	}
	if !f.Closed && hasSchedule && len(field) >= 2 {
		for _, team := range field {
			f.Candidates = append(f.Candidates, team)
		}
		slices.SortFunc(f.Candidates, func(a, b PlayoffTeam) int {
			if cmp := strings.Compare(a.Name, b.Name); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.ID.Value.String(), b.ID.Value.String())
		})
		f.Key = f.fingerprint(id)
	}
	return f
}

func (f *FinalPrediction) observeField(matches []KnockoutMatch) map[common.TeamID]PlayoffTeam {
	field := map[common.TeamID]PlayoffTeam{}
	finals := 0
	for _, m := range matches {
		if m.Status == competition.MatchCancelled {
			continue
		}
		f.observeStart(m)
		if m.Status == competition.MatchForfeit {
			continue
		}
		for _, team := range []PlayoffTeam{m.First, m.Second} {
			if team.ID != (common.TeamID{}) && strings.TrimSpace(team.Name) != "" {
				field[team.ID] = team
			}
		}
		if m.Code == "grand_final" || m.Code == "final" {
			finals++
			f.Actual = m.finalPair()
		}
	}
	if finals != 1 {
		f.Actual = nil
	}
	return field
}

func (f *FinalPrediction) observeStart(m KnockoutMatch) {
	if m.Status != competition.MatchNotStarted && m.Status != competition.MatchPostponed {
		f.Closed = true
	}
	for _, at := range []*time.Time{m.Scheduled, m.Started} {
		if at != nil && !at.IsZero() && (f.Deadline.IsZero() || at.Before(f.Deadline)) {
			f.Deadline = *at
		}
	}
}

func (m KnockoutMatch) finalPair() *FinalPair {
	if m.Status != competition.MatchFinished || m.Result == nil || m.Result.First == m.Result.Second ||
		m.First.ID == (common.TeamID{}) || m.Second.ID == (common.TeamID{}) || m.First.ID == m.Second.ID {
		return nil
	}
	if m.Result.First > m.Result.Second {
		return &FinalPair{Winner: m.First, Other: m.Second}
	}
	return &FinalPair{Winner: m.Second, Other: m.First}
}

func (f FinalPrediction) fingerprint(event common.EventID) string {
	h := sha256.New()
	_, _ = fmt.Fprintln(h, event.Value, f.Deadline.UnixNano())
	if f.Saved != nil {
		_, _ = fmt.Fprintln(h, f.Saved.Revision)
	}
	for _, t := range f.Candidates {
		_, _ = fmt.Fprintln(h, t.ID.Value, t.Name)
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}

func (f FinalPrediction) Accepts(c PlayoffChoice) bool {
	if f.Closed || c.Key == "" || c.Key != f.Key || c.Winner == c.Other {
		return false
	}
	has := func(id common.TeamID) bool {
		return slices.ContainsFunc(f.Candidates, func(t PlayoffTeam) bool { return t.ID == id })
	}
	return has(c.Winner) && has(c.Other)
}

type FinalResult struct {
	Champion  bool
	Finalists int
}

func (f FinalPrediction) Result() *FinalResult {
	if f.Actual == nil || f.Saved == nil || f.Late {
		return nil
	}
	result := FinalResult{Champion: f.Saved.Winner.ID == f.Actual.Winner.ID}
	for _, t := range []PlayoffTeam{f.Saved.Winner, f.Saved.Other} {
		if t.ID == f.Actual.Winner.ID || t.ID == f.Actual.Other.ID {
			result.Finalists++
		}
	}
	return &result
}
