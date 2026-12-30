package scoring

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/bits"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type DuelScope string

const (
	DuelDay         DuelScope = "day"
	DuelEvent       DuelScope = "event"
	DuelPicks       DuelScope = "picks"
	DuelPickLimit             = 12
	DuelHistoryPage           = 6
)

var ErrDuelUnavailable = errors.New("duel unavailable")

type DuelOption struct {
	Poll                 common.PollID
	EventID              common.EventID
	Event, First, Second string
	ClosesAt             time.Time
}

// A reordered keyboard must never select a different match by position.
func DuelFingerprint(options []DuelOption, zone *time.Location) string {
	h := sha256.New()
	_, _ = fmt.Fprintln(h, zone.String())
	for _, o := range options {
		_, _ = fmt.Fprintf(h, "%s %s %d %q %q\n", o.Poll.Value, o.EventID.Value, o.ClosesAt.UnixNano(), o.First, o.Second)
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:9])
}

type DuelSelection struct {
	Scope       DuelScope
	Fingerprint string
	Mask        uint16
}

type DuelPlan struct {
	Event               common.EventID
	Start, End, Expires time.Time
	Polls               []common.PollID
}

func (s DuelSelection) Plan(options []DuelOption, zone *time.Location, now time.Time) (DuelPlan, error) {
	var p DuelPlan
	visible := options[:min(len(options), DuelPickLimit)]
	if s.Mask == 0 || s.Mask>>len(visible) != 0 || s.Fingerprint != DuelFingerprint(visible, zone) {
		return p, ErrDuelUnavailable
	}
	if s.Scope != DuelPicks && (s.Mask&(s.Mask-1)) != 0 {
		return p, ErrDuelUnavailable
	}
	anchor := visible[bits.TrailingZeros16(s.Mask)]
	switch s.Scope {
	case DuelDay:
		d := anchor.ClosesAt.In(zone)
		p.Start = time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, zone)
		p.End = p.Start.AddDate(0, 0, 1)
	case DuelEvent:
		p.Event = anchor.EventID
	case DuelPicks:
	default:
		return p, ErrDuelUnavailable
	}
	p.Expires = now.Add(24 * time.Hour)
	for i, o := range options {
		if !s.includes(p, i, o) {
			continue
		}
		if !o.ClosesAt.After(now) {
			return DuelPlan{}, ErrDuelUnavailable
		}
		p.Polls = append(p.Polls, o.Poll)
		if o.ClosesAt.Before(p.Expires) {
			p.Expires = o.ClosesAt
		}
	}
	return p, nil
}

func (s DuelSelection) includes(p DuelPlan, i int, o DuelOption) bool {
	switch s.Scope {
	case DuelDay:
		return !o.ClosesAt.Before(p.Start) && o.ClosesAt.Before(p.End)
	case DuelEvent:
		return o.EventID == p.Event
	default:
		return s.Mask&(1<<i) != 0
	}
}

type DuelSeat struct {
	Chat        common.ChatID
	Host, Guest common.UserID
}

type DuelSummary struct {
	DuelSeat
	ID                               common.RequestID
	Scope                            DuelScope
	Event, Zone, HostName, GuestName string
	Start, Created, Expires          time.Time
}

type DuelMatch struct {
	First, Second           string
	ClosesAt                time.Time
	MessageID, TopicID      *int64
	Closed, Corrected       bool
	Host, Guest, Actual     *competition.MatchScore
	HostPoints, GuestPoints int
}

type Duel struct {
	DuelSummary
	Finished bool
	Matches  []DuelMatch
}

type DuelScore struct {
	Played, HostPoints, GuestPoints, HostVotes, GuestVotes int
}

func (d Duel) Score() DuelScore {
	var score DuelScore
	if d.Guest.Value <= 0 {
		return score
	}
	for _, m := range d.Matches {
		if !m.Closed || m.Actual == nil {
			continue
		}
		score.Played++
		if m.Host != nil {
			score.HostVotes++
			score.HostPoints += m.HostPoints
		}
		if m.Guest != nil {
			score.GuestVotes++
			score.GuestPoints += m.GuestPoints
		}
	}
	return score
}

type DuelRepository interface {
	DuelOptions(context.Context, common.ChatID, time.Time) ([]DuelOption, error)
	CreateDuel(context.Context, common.ChatID, common.UserID, DuelSelection, time.Time) (common.RequestID, error)
	DuelSeat(context.Context, common.RequestID, common.UserID, time.Time) (DuelSeat, error)
	AcceptDuel(context.Context, common.RequestID, common.UserID, time.Time) error
	RevokeDuel(context.Context, common.RequestID, common.UserID) error
	Duel(context.Context, common.RequestID, common.UserID, time.Time) (Duel, error)
	Duels(context.Context, common.ChatID, common.UserID, time.Time, int) ([]DuelSummary, error)
}
