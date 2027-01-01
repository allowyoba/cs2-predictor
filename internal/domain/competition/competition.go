// Package competition holds the tournament/match domain: events, teams,
// matches, and the series-format scoring math that also drives Telegram
// poll-option generation — no adapter or app package may be imported here.
package competition

import (
	"fmt"
	"strings"
	"time"

	"cybersport-predictor/internal/platform/common"
)

type GameCode string

const (
	GameCS2   GameCode = "CS2"
	GameDota2 GameCode = "DOTA2"
)

// Games lists every supported GameCode, in the order chat settings/UI
// should present them.
var Games = []GameCode{GameCS2, GameDota2}

type EventStatus string

const (
	EventUpcoming  EventStatus = "UPCOMING"
	EventRunning   EventStatus = "RUNNING"
	EventFinished  EventStatus = "FINISHED"
	EventCancelled EventStatus = "CANCELLED"
)

type MatchStatus string

const (
	MatchNotStarted MatchStatus = "NOT_STARTED"
	MatchRunning    MatchStatus = "RUNNING"
	MatchFinished   MatchStatus = "FINISHED"
	MatchPostponed  MatchStatus = "POSTPONED"
	MatchCancelled  MatchStatus = "CANCELLED"
	MatchForfeit    MatchStatus = "FORFEIT"
)

type SeriesKind string

const (
	BestOf    SeriesKind = "BEST_OF"
	FixedMaps SeriesKind = "FIXED_MAPS"
	FirstTo   SeriesKind = "FIRST_TO"
)

type Outcome string

const (
	OutcomeFirst  Outcome = "FIRST"
	OutcomeSecond Outcome = "SECOND"
	OutcomeDraw   Outcome = "DRAW"
)

// SeriesFormat describes how a match's series is scored: best-of-N,
// fixed-maps-N, or first-to-N. Size must be > 0 — construct with
// NewSeriesFormat, which validates it.
type SeriesFormat struct {
	Kind SeriesKind
	Size int
}

// NewSeriesFormat validates size > 0.
func NewSeriesFormat(kind SeriesKind, size int) (SeriesFormat, error) {
	if size <= 0 {
		return SeriesFormat{}, fmt.Errorf("series size must be positive")
	}
	return SeriesFormat{Kind: kind, Size: size}, nil
}

// PossibleScores enumerates every final score this format can produce.
// The order is load-bearing, not cosmetic — it becomes the Telegram poll
// option index.
func (f SeriesFormat) PossibleScores() []MatchScore {
	switch f.Kind {
	case BestOf:
		target := f.Size/2 + 1
		scores := make([]MatchScore, 0, target*2)
		for i := 0; i < target; i++ {
			scores = append(scores, MatchScore{First: target, Second: i})
		}
		for i := target - 1; i >= 0; i-- {
			scores = append(scores, MatchScore{First: i, Second: target})
		}
		return scores
	case FirstTo:
		n := f.Size
		scores := make([]MatchScore, 0, n*2)
		for i := 0; i < n; i++ {
			scores = append(scores, MatchScore{First: n, Second: i})
		}
		for i := n - 1; i >= 0; i-- {
			scores = append(scores, MatchScore{First: i, Second: n})
		}
		return scores
	case FixedMaps:
		n := f.Size
		scores := make([]MatchScore, 0, n+1)
		for first := n; first >= 0; first-- {
			scores = append(scores, MatchScore{First: first, Second: n - first})
		}
		return scores
	default:
		return nil
	}
}

// IsFinalScore checks a provider result without expanding all possible scores.
func (f SeriesFormat) IsFinalScore(s MatchScore) bool {
	if f.Size <= 0 || s.First < 0 || s.Second < 0 {
		return false
	}
	switch f.Kind {
	case BestOf, FirstTo:
		return s.First != s.Second && max(s.First, s.Second) == f.ExactPoints()
	case FixedMaps:
		return s.First == f.Size-s.Second
	}
	return false
}

// Label renders the short format tag shown in polls and notifications:
// "FT<n>" for FIRST_TO, "BO<n>" for both BEST_OF and FIXED_MAPS (FIXED_MAPS
// is intentionally labeled "BO<n>" too, not "FM<n>").
func (f SeriesFormat) Label() string {
	if f.Kind == FirstTo {
		return fmt.Sprintf("FT%d", f.Size)
	}
	return fmt.Sprintf("BO%d", f.Size)
}

// ExactPoints is the number of points awarded for guessing the exact final
// score with this format.
func (f SeriesFormat) ExactPoints() int {
	switch f.Kind {
	case BestOf:
		return f.Size/2 + 1
	default: // FirstTo, FixedMaps
		return f.Size
	}
}

// MatchScore is a final (or predicted) score. Both values must be
// non-negative — construct with NewMatchScore to get that validated, or use
// the struct literal directly when values are already known-non-negative
// (e.g. decoded from the DB).
type MatchScore struct {
	First  int
	Second int
}

func NewMatchScore(first, second int) (MatchScore, error) {
	if first < 0 || second < 0 {
		return MatchScore{}, fmt.Errorf("match score components must be non-negative")
	}
	return MatchScore{First: first, Second: second}, nil
}

// String formats as "first:second" — used both for poll option labels and
// as the settlement result-hash string, so this exact format is
// load-bearing.
func (s MatchScore) String() string {
	return fmt.Sprintf("%d:%d", s.First, s.Second)
}

func (s MatchScore) Outcome() Outcome {
	switch {
	case s.First > s.Second:
		return OutcomeFirst
	case s.Second > s.First:
		return OutcomeSecond
	default:
		return OutcomeDraw
	}
}

type Team struct {
	ID         common.TeamID
	Name       string
	ExternalID string
	// LogoURL is the crest the match provider published — PandaScore, the
	// one source that covers every game here, collected as a by-product of
	// the match sync. Empty when the provider published none.
	LogoURL string
	// HLTVLogoURL is the crest HLTV publishes in its own ranking:
	// Counter-Strike only, ranked teams only, and the picture that
	// audience recognises. Read through LogoFor rather than directly.
	HLTVLogoURL string
	// Location is the provider's ISO-3166 alpha-2 country code when known
	// (PandaScore exposes it on team/opponent objects, e.g. "DE", "RU").
	Location string
	// HLTVLocation is the same code as HLTV's ranking reports it:
	// Counter-Strike only, ranked teams only. HLTV decides it from the
	// roster rather than from where the organisation is registered, which
	// is what a flag beside a team name is meant to say. Read through
	// LocationFor rather than directly.
	HLTVLocation string
}

// LocationFor picks the country to draw a flag from, mirroring LogoFor:
// preferHLTV asks for HLTV's answer and falls back to the provider's when
// HLTV has none — which is most teams, since its ranking lists thirty.
func (t Team) LocationFor(preferHLTV bool) string {
	if preferHLTV && t.HLTVLocation != "" {
		return t.HLTVLocation
	}
	if t.Location != "" {
		return t.Location
	}
	return t.HLTVLocation
}

// LogoFor picks the crest to show. preferHLTV asks for HLTV's picture and
// falls back to the provider's when HLTV has none — which is most teams,
// since its ranking lists thirty and a qualifier field is much larger.
// Without a crest from either source the caller renders the team's
// initials instead, the way the Mini App already does.
func (t Team) LogoFor(preferHLTV bool) string {
	if preferHLTV && t.HLTVLogoURL != "" {
		return t.HLTVLogoURL
	}
	if t.LogoURL != "" {
		return t.LogoURL
	}
	return t.HLTVLogoURL
}

// EventTier is the provider-reported prestige tier of a tournament
// ("s" being the highest, e.g. Majors and top international LANs). An
// empty/unrecognized value means the provider didn't report one.
type EventTier string

const (
	TierS        EventTier = "s"
	TierA        EventTier = "a"
	TierB        EventTier = "b"
	TierC        EventTier = "c"
	TierD        EventTier = "d"
	TierUnranked EventTier = "unranked"
	TierUnknown  EventTier = ""
)

// IsTopTier is true for S and A tier events — the ones the "/events top"
// search filter (Catalog.SearchEvents's topTierOnly) restricts results to.
func (t EventTier) IsTopTier() bool {
	return t == TierS || t == TierA
}

// Badge is the emoji prefix (including trailing space) shown next to an
// event's name in Telegram listings — distinct per tier so S doesn't read
// identically to A, with lower tiers left unbadged since they're not what a
// chat is trying to pick out of a search result. Returns "" for
// unrecognized/unranked/unknown tiers.
func (t EventTier) Badge() string {
	switch t {
	case TierS:
		return "🌟 "
	case TierA:
		return "⭐ "
	case TierB:
		return "🔹 "
	default:
		return ""
	}
}

type Event struct {
	ID         common.EventID
	Game       GameCode
	Name       string
	ExternalID string
	Status     EventStatus
	StartsAt   *time.Time
	EndsAt     *time.Time
	Provider   string // defaults to "PANDASCORE" at construction sites
	Tier       EventTier
}

// IsSubscribable reports whether the event should be offered for new
// subscriptions. EndsAt is checked as a defensive guard against a stale
// provider status between catalog refreshes.
func (e Event) IsSubscribable(now time.Time) bool {
	if e.Status == EventFinished || e.Status == EventCancelled {
		return false
	}
	if e.EndsAt != nil && !e.EndsAt.After(now) {
		return false
	}
	return true
}

type MapScore struct {
	Position int    `json:"position"`
	Name     string `json:"name"`
	First    int    `json:"first"`
	Second   int    `json:"second"`
}

// GameResult keeps provider identities until team canonicalization.
type GameResult struct {
	ExternalID       string
	WinnerExternalID string
	DurationSeconds  int
}

type Match struct {
	GameResults            []GameResult `json:"-"`
	TournamentVenue        string       `json:"-"`
	Round                  PlayoffRound `json:"-"`
	Maps                   []MapScore
	ID                     common.MatchID
	EventID                common.EventID
	ExternalID             string
	FirstTeam              *Team
	SecondTeam             *Team
	Stage                  *string
	ScheduledAt            *time.Time
	ActualStartedAt        *time.Time
	FinishedAt             *time.Time
	Status                 MatchStatus
	Format                 SeriesFormat
	Score                  *MatchScore
	StageExternalID        *string
	PollScheduleObservedAt *time.Time `json:"-"`
	// Streams are the broadcasts the provider reported for this match —
	// not every match has one, and a lower-tier match having none is
	// normal, not a mapping bug.
	Streams []Stream
}

// Stream is one broadcast of a match, as reported by the data provider
// (PandaScore's streams_list). JSON tags also define notification and SQL wire formats.
type Stream struct {
	// Language is the provider's own ISO 639-1 code ("ru", "en"), compared
	// case-insensitively since providers are inconsistent about casing.
	Language string `json:"language"`
	URL      string `json:"url"`
	// Main is the provider's featured broadcast; always Official when true
	// (per PandaScore's field docs).
	Main     bool `json:"main"`
	Official bool `json:"official"`
}

// StreamFor picks the broadcast to show a chat that prefers `preferred`:
// the main (always-official) stream in that language, then any official one
// in it, then the same two in English as a fallback. Unofficial community
// channels are never linked, and a chat preferring English gets no second
// fallback — English is already the fallback.
func (m Match) StreamFor(preferred common.LocaleCode) (Stream, bool) {
	for _, lang := range []string{preferred.Language(), common.LocaleEN.Language()} {
		if s, ok := m.officialStream(lang); ok {
			return s, true
		}
	}
	return Stream{}, false
}

// officialStream returns lang's main broadcast, or failing that any other
// official one in lang.
func (m Match) officialStream(lang string) (Stream, bool) {
	var official *Stream
	for i, s := range m.Streams {
		if !strings.EqualFold(s.Language, lang) {
			continue
		}
		if s.Main {
			return s, true
		}
		if s.Official && official == nil {
			official = &m.Streams[i]
		}
	}
	if official != nil {
		return *official, true
	}
	return Stream{}, false
}

// ParticipantsKnown is true only once both teams are resolved (qualifier
// slots are nil until known).
func (m Match) ParticipantsKnown() bool {
	return m.FirstTeam != nil && m.SecondTeam != nil
}

// ShouldCancelPrediction is true only for CANCELLED or FORFEIT — POSTPONED
// matches are rescheduled instead, not cancelled.
func (m Match) ShouldCancelPrediction() bool {
	return m.Status == MatchCancelled || m.Status == MatchForfeit
}

// InTeamOrder preserves immutable poll sides when a provider reverses a fixture.
func (m Match) InTeamOrder(first, second common.TeamID) (Match, bool) {
	if m.FirstTeam == nil || m.SecondTeam == nil {
		return m, false
	}
	if m.FirstTeam.ID == first && m.SecondTeam.ID == second {
		return m, true
	}
	if m.FirstTeam.ID != second || m.SecondTeam.ID != first {
		return m, false
	}
	m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
	if m.Score != nil {
		m.Score = &MatchScore{First: m.Score.Second, Second: m.Score.First}
	}
	m.Maps = append([]MapScore(nil), m.Maps...)
	for i := range m.Maps {
		m.Maps[i].First, m.Maps[i].Second = m.Maps[i].Second, m.Maps[i].First
	}
	return m, true
}

type DeadlineResponse struct {
	Check      MatchDeadlineCheck
	ObservedAt time.Time
	Payload    []byte
}

type MatchDeadlineCheck struct {
	Attempt    int
	Revision   int64
	Version    int64
	MatchID    common.MatchID
	EventID    common.EventID
	ExternalID string
	Game       GameCode
	Deadline   time.Time
}

// ConfirmGames checks the whole series before accepting any individual winner.
func (m Match) ConfirmGames(games []GameResult) bool {
	if m.Status != MatchFinished || m.Score == nil || !m.distinctExternalTeams() || !m.Format.IsFinalScore(*m.Score) || len(games) != m.Score.First+m.Score.Second {
		return false
	}
	seen := make(map[string]bool, len(games))
	var wins MatchScore
	for _, g := range games {
		if seen[g.ExternalID] || g.ExternalID == "" || g.WinnerExternalID == "" || m.Format.IsFinalScore(wins) {
			return false
		}
		seen[g.ExternalID] = true
		switch g.WinnerExternalID {
		case m.FirstTeam.ExternalID:
			wins.First++
		case m.SecondTeam.ExternalID:
			wins.Second++
		default:
			return false
		}
	}
	return wins == *m.Score
}

func (m Match) distinctExternalTeams() bool {
	return m.ParticipantsKnown() && m.FirstTeam.ExternalID != "" && m.SecondTeam.ExternalID != "" && m.FirstTeam.ExternalID != m.SecondTeam.ExternalID
}

// SnapshotSchedule follows the active collector across restarts.
type SnapshotSchedule struct {
	Regular, Full time.Time
	FullStarted   bool
	Retry         []common.EventID
}
