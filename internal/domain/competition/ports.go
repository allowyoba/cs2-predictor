package competition

import (
	"context"
	"errors"

	"cybersport-predictor/internal/platform/common"
)

// ErrEventNotFound/ErrMatchNotFound mark a lookup that was expected to
// succeed (e.g. an event referenced by a match that must already exist)
// failing — callers can distinguish this from other persistence errors via
// errors.Is. Catalog.FindEvent/FindMatch themselves keep returning (nil,
// nil) for a plain "not found" on an optional lookup; these sentinels are
// for call sites where the referenced entity is a required invariant.
var (
	ErrEventNotFound = errors.New("event not found")
	ErrMatchNotFound = errors.New("match not found")
)

var ErrProviderQuota = errors.New("competition provider quota exhausted")

type TeamBalance struct {
	Wins   int
	Losses int
	Draws  int
}

type MatchFacts struct {
	FirstEventBalance  TeamBalance
	SecondEventBalance TeamBalance
	FirstForm          TeamBalance `json:"-"`
	SecondForm         TeamBalance `json:"-"`
	HeadToHead         TeamBalance `json:"-"`
}

// MatchFactsCatalog is an optional extension implemented by catalogs that can
// derive compact pre-match facts from already cached data. Telegram checks it
// with a type assertion so external/fake Catalog implementations need not
// implement it. MatchFacts takes the already-loaded Match (not just its id)
// so a caller that already fetched the match (as PollGateway.Send does) need
// not pay for a second identical lookup.
type MatchFactsCatalog interface {
	MatchFacts(ctx context.Context, match *Match) (MatchFacts, error)
}

// Catalog is the persistence port for events and matches.
type Catalog interface {
	// games restricts results to those GameCodes — a chat that hasn't
	// enabled any game (empty games) sees nothing, not everything.
	SearchEvents(ctx context.Context, query string, limit int, topTierOnly bool, games []GameCode) ([]Event, error)
	// SearchTeams finds teams by a case-insensitive substring of their name,
	// restricted to games (same "no games enabled, no results" rule as
	// SearchEvents), for the team-follow subscribe flow's search-then-pick
	// step.
	SearchTeams(ctx context.Context, query string, limit int, games []GameCode) ([]Team, error)
	// FindTeam resolves one team by id, returning (nil, nil) when there is
	// none. A callback only carries an id, so a fresh tap needs this — before
	// it existed, the only way to get a team's name back was to page through
	// SearchTeams("") per game, which silently started returning the raw id
	// once a game passed the page size.
	FindTeam(ctx context.Context, id common.TeamID) (*Team, error)
	FindEvent(ctx context.Context, id common.EventID) (*Event, error)
	// FindEvents batch-fetches events by id in a single round trip — used to
	// avoid an N+1 query pattern when rendering a list backed by several
	// event ids (e.g. a chat's subscriptions). Missing ids are silently
	// omitted from the result rather than erroring.
	FindEvents(ctx context.Context, ids []common.EventID) ([]Event, error)
	FindMatch(ctx context.Context, id common.MatchID) (*Match, error)
	FindUnstartedMatches(ctx context.Context, eventID common.EventID) ([]Match, error)
	// FindUnstartedMatchesForEvents batch-fetches not-started matches across
	// several events in a single round trip, for the same N+1-avoidance
	// reason as FindEvents.
	FindUnstartedMatchesForEvents(ctx context.Context, eventIDs []common.EventID) ([]Match, error)
	// FindPlayableMatchesForEvents includes matches under way and postponed
	// matches with a future start time.
	//
	// A match doesn't stop existing when it kicks off. It is at its most
	// interesting between the poll closing and the result landing, and a
	// screen called "what's on" that drops it at exactly that moment is
	// answering a different question than the one being asked. Separate
	// from FindUnstartedMatchesForEvents because the poll pipeline must
	// keep its narrower meaning: a poll on a match already in play is a
	// poll nobody can answer.
	FindPlayableMatchesForEvents(ctx context.Context, eventIDs []common.EventID) ([]Match, error)
	FindMatches(ctx context.Context, eventID common.EventID) ([]Match, error)
	SaveEvent(ctx context.Context, event Event) (Event, error)
	SaveMatch(ctx context.Context, match Match) (Match, error)
}

// LiveMatchCatalog is an optional extension, checked with a type assertion
// like MatchFactsCatalog: which of these events have a match in play right
// now. It exists so the match sync can tell a tournament that is actually
// being played from one that merely hasn't finished yet — the difference
// between "poll this every few minutes" and "poll this twice an hour".
type LiveMatchCatalog interface {
	EventsWithLiveMatches(ctx context.Context, eventIDs []common.EventID) ([]common.EventID, error)
}

// DataProvider is an external competition-data feed (PandaScore today).
// Implementations must resolve the supplied canonical Events back to their
// own provider-specific ids before fetching matches — Matches isn't a pure
// pass-through by EventID.
type DataProvider interface {
	ProviderName() string
	UpcomingEvents(ctx context.Context) ([]Event, error)
	// Matches may return completed batches alongside an error from a failed batch.
	Matches(ctx context.Context, events []Event) ([]Match, error)
}

// PartialMatchFetchError identifies the failed events when other events were fetched.
type PartialMatchFetchError struct {
	FailedEventIDs []common.EventID
	Cause          error
}

func (e *PartialMatchFetchError) Error() string { return e.Cause.Error() }
func (e *PartialMatchFetchError) Unwrap() error { return e.Cause }

// AvailableEventsCatalog excludes active subscriptions before pagination.
type AvailableEventsCatalog interface {
	AvailableEventPage(context.Context, common.ChatID, string, int, int, bool, []GameCode) ([]Event, error)
}
