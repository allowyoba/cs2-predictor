package prediction

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"fmt"
	"time"
)

var ErrOddsQuota = errors.New("odds request budget exhausted")

var ErrOddsDeferred = errors.New("odds requests deferred")

var ErrOddsVoteSuperseded = errors.New("a newer contest vote exists")

var ErrOddsContestClosed = errors.New("odds contest is not open")

type OddsMode string

const (
	OddsInstant  OddsMode = "INSTANT"
	OddsInfo     OddsMode = "INFO"
	OddsWait     OddsMode = "WAIT"
	OddsLate     OddsMode = "LATE"
	OddsSeparate OddsMode = "SEPARATE"
)

type OddsPolicy struct {
	Enabled  bool     `json:"enabled"`
	Mode     OddsMode `json:"mode"`
	Rankings string   `json:"rankings"`
	Primary  string   `json:"primary"`
}

func DefaultOddsPolicy() OddsPolicy {
	return OddsPolicy{Mode: OddsInfo, Rankings: "BOTH", Primary: "STANDARD"}
}
func (p OddsPolicy) Validate() error {
	if p.Mode != OddsInstant && p.Mode != OddsInfo && p.Mode != OddsWait && p.Mode != OddsLate && p.Mode != OddsSeparate {
		return fmt.Errorf("invalid odds publication mode")
	}
	if p.Rankings != "BOTH" && p.Rankings != "SINGLE" {
		return fmt.Errorf("invalid ranking display")
	}
	if p.Primary != "STANDARD" && p.Primary != "ODDS" {
		return fmt.Errorf("invalid primary ranking")
	}
	return nil
}
func (p OddsPolicy) ShowStandard() bool { return p.Rankings != "SINGLE" || p.Primary != "ODDS" }
func (p OddsPolicy) ShowOdds() bool     { return p.Rankings != "SINGLE" || p.Primary == "ODDS" }

type OddsPolicyStore interface {
	OddsPolicy(context.Context, common.ChatID) (OddsPolicy, error)
	SetOddsPolicy(context.Context, common.ChatID, OddsPolicy) error
}
type OddsPlan struct {
	Mode     OddsMode
	Snapshot *OddsSnapshot
	Defer    bool
	Final    bool
}
type OddsPolicyPreparer interface {
	PreparePolicy(context.Context, competition.Match, common.ChatID) (OddsPlan, error)
}

// OddsWindow coalesces retries across restarts and chats. Values are policy windows, not bookmaker publication guarantees.
func OddsWindow(start, now time.Time) int {
	left := start.Sub(now)
	switch {
	case left > 24*time.Hour:
		return 0
	case left > 6*time.Hour:
		return 1
	case left > 3*time.Hour:
		return 2
	case left > time.Hour:
		return 3
	default:
		return 4
	}
}

type OddsWork struct {
	MatchID common.MatchID
	Window  int
	Late    bool
}
type OddsNotice struct {
	Market bool   `json:"market,omitempty"`
	PollID string `json:"pollId"`
	ChatID int64  `json:"chatId"`
}

func OddsPollMatches(p Poll, m *competition.Match, now time.Time) bool {
	if m == nil || !m.ParticipantsKnown() || m.ScheduledAt == nil {
		return false
	}
	if m.Status != competition.MatchNotStarted || !now.Before(*m.ScheduledAt) || !p.ClosesAt.Equal(*m.ScheduledAt) {
		return false
	}
	return p.FirstTeamID == m.FirstTeam.ID && p.SecondTeamID == m.SecondTeam.ID
}

type OddsBatchProvider interface {
	MatchOddsBatch(context.Context, []competition.Match, competition.GameCode) (map[common.MatchID]*OddsSnapshot, error)
}

// OddsBatchDiagnostics supplies a reason for completed lookups without changing the quote contract.
type OddsBatchDiagnostics interface {
	MatchOddsBatchWithReasons(context.Context, []competition.Match, competition.GameCode, map[common.MatchID]string) (map[common.MatchID]*OddsSnapshot, error)
}

// OddsPreset leaves the points scale untouched unless the preset explicitly selects one.
func OddsPreset(name string) (OddsPolicy, *competition.PointsMode, error) {
	p := DefaultOddsPolicy()
	p.Enabled = true
	switch name {
	case "points":
		p.Enabled = false
		p.Rankings = "SINGLE"
	case "info":
		p.Rankings = "SINGLE"
	case "dual":
		p.Mode = OddsInstant
		mode := competition.PointsSeries
		return p, &mode, nil
	case "contest":
		p.Mode = OddsSeparate
	default:
		return OddsPolicy{}, nil, errors.New("invalid odds preset")
	}
	return p, nil, nil
}
