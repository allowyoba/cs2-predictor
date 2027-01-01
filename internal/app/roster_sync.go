package app

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// defaultRosterTeamsPerRun bounds how many teams one pass asks the match
// provider about. Rosters change on a transfer, not on a tick, so there is
// nothing to gain from sweeping the whole catalogue every run — and the teams
// that matter are the ones with a match coming up, which is a short list.
const defaultRosterTeamsPerRun = 60

// PlayerStore is the write side of the roster pipeline: the player catalogue,
// each feed's own key for a player, and who is on a team now.
type PlayerStore interface {
	competition.RosterRepository
	ObserveProviderRoster(context.Context, common.TeamID, []competition.RosterMember) (bool, error)
	// SavePlayerIdentity records another feed's name for a player already on
	// record, reporting false when that feed's key belongs to somebody else.
	SavePlayerIdentity(ctx context.Context, id common.PlayerID, source, externalID, externalName, confidence string) (bool, error)
}

// RosterSync keeps the player catalogue and each team's roster current, and
// pairs the two feeds that report players: PandaScore, which gives them an id
// and a nickname, and HLTV, which gives a nickname on a ranking and nothing
// else.
//
// The pairing is deliberately done inside one team's roster at a time. A
// nickname isn't unique across the scene, so matching them globally would
// eventually attach somebody's subscription to a different person with the
// same handle; two players on one roster never share a nickname, so scoped
// that way the nickname is a key. See enrichment.MatchRoster.
type RosterSync struct {
	Interval      time.Duration
	Metrics       *Metrics
	Catalog       RosterTargets
	Subscriptions subscription.Repository
	FollowFeed    subscription.FeedRepository
	Provider      competition.RosterProvider
	Players       PlayerStore
	// Rankings is where HLTV's roster comes from — it arrives as a
	// by-product of the ranking sync, not from a feed of its own.
	Rankings enrichment.RankingRepository
	// Appearance fills in a crest the match payload did not carry. Nil
	// leaves the crests exactly as the match sync found them.
	Appearance competition.TeamAppearanceWriter
	Lock       common.ClusterLock
	Log        *slog.Logger
	// TeamsPerRun overrides defaultRosterTeamsPerRun; zero uses it.
	TeamsPerRun int
}

func (s *RosterSync) teamsPerRun() int {
	if s.TeamsPerRun <= 0 {
		return defaultRosterTeamsPerRun
	}
	return s.TeamsPerRun
}

func (s *RosterSync) Dispatch(ctx context.Context) {
	if s.Provider == nil {
		return
	}
	_, err := s.Lock.Execute(ctx, "cs2predictor:roster-sync", func(ctx context.Context) error {
		return s.sync(ctx)
	})
	if err != nil {
		s.Log.Error("roster sync failed", "reason", common.OperationalFailure(err))
	}
}

func (s *RosterSync) sync(ctx context.Context) error {
	byGame, err := s.teamsToRefresh(ctx)
	if err != nil {
		return err
	}
	for game, teams := range byGame {
		if err := s.syncGame(ctx, game, teams); err != nil {
			// One game's provider having a bad day must not cost the other
			// game its rosters — the same per-game resilience the event
			// sync applies.
			s.Log.Error("roster sync failed for one game, continuing with the rest", "game", game, "reason", common.OperationalFailure(err))
		}
	}
	return nil
}

type RosterTargets interface {
	ClaimRosterTeams(context.Context, []common.EventID, int, time.Duration) (map[competition.GameCode][]competition.Team, error)
}

// teamsToRefresh is every team with a match still to play (or in play) across
// the tournaments somebody follows, grouped by game. A team nobody is about
// to watch isn't worth a request.
func (s *RosterSync) teamsToRefresh(ctx context.Context) (map[competition.GameCode][]competition.Team, error) {
	eventIDs, err := s.Subscriptions.ActiveEventIDs(ctx)
	if err != nil {
		return nil, err
	}
	if s.FollowFeed != nil {
		ids, err := s.FollowFeed.CandidateEventIDs(ctx)
		if err != nil {
			return nil, err
		}
		eventIDs = append(eventIDs, ids...)
	}
	if len(eventIDs) == 0 {
		return nil, nil
	}
	return s.Catalog.ClaimRosterTeams(ctx, eventIDs, s.teamsPerRun(), s.Interval)
}

func (s *RosterSync) syncGame(ctx context.Context, game competition.GameCode, teams []competition.Team) error {
	if len(teams) == 0 {
		return nil
	}
	externalIDs := make([]string, 0, len(teams))
	byExternalID := make(map[string]competition.Team, len(teams))
	for _, team := range teams {
		externalIDs = append(externalIDs, team.ExternalID)
		byExternalID[team.ExternalID] = team
	}
	rosters, err := s.Provider.Rosters(ctx, game, externalIDs)
	if err != nil {
		return err
	}

	stored := make([]common.TeamID, 0, len(rosters))
	counts, duplicate, missing := rosterResponseCounts(byExternalID, rosters)
	var empty, filtered, failed, pending int
	for _, roster := range rosters {
		team, ok := byExternalID[roster.ExternalTeamID]
		if !ok || counts[roster.ExternalTeamID] != 1 {
			continue
		}
		// The crest is worth taking even from a team whose roster is empty:
		// the two are independent answers, and this one is the whole reason
		// most teams in play had no picture.
		s.fillAppearance(ctx, team, roster)
		if roster.FilteredPlayers > 0 || !validRosterPlayers(roster.Players) {
			filtered++
			continue
		}
		if len(roster.Players) == 0 {
			empty++
			// Nothing published isn't the same as nobody on the team, and
			// replacing a stored roster with an empty one would wipe it.
			continue
		}
		applied, err := s.storeRoster(ctx, game, team, roster)
		if err != nil {
			failed++
			s.Log.Error("roster store failed for one team, continuing with the rest",
				"game", game, "reason", common.OperationalFailure(err))
			continue
		}
		if !applied {
			pending++
			continue
		}
		stored = append(stored, team.ID)
	}
	s.Log.Info("rosters stored", "game", game, "asked", len(teams), "stored", len(stored), "rostersEmpty", empty, "rostersFiltered", filtered, "rostersDuplicate", duplicate, "rostersMissing", missing, "failed", failed, "awaitingConfirmation", pending)
	return s.pairWithHLTV(ctx, game, stored)
}

// fillAppearance hands the provider's full-object crest and country to the
// catalogue. Best effort: a crest is decoration, and losing the roster over
// one would be a bad trade.
func (s *RosterSync) fillAppearance(ctx context.Context, team competition.Team, roster competition.ProviderRoster) {
	if s.Appearance == nil || (roster.LogoURL == "" && roster.Location == "") {
		return
	}
	if err := s.Appearance.FillTeamAppearance(ctx, team.ID, roster.LogoURL, roster.Location); err != nil {
		s.Log.Warn("team appearance fill failed", "reason", common.OperationalFailure(err))
	}
}

func (s *RosterSync) storeRoster(ctx context.Context, game competition.GameCode, team competition.Team,
	roster competition.ProviderRoster) (applied bool, resultErr error) {
	start := time.Now()
	defer s.observeStore(start, &resultErr, &applied, len(roster.Players))
	existing, err := s.Players.Roster(ctx, team.ID)
	if err != nil {
		return false, err
	}
	candidates := make([]enrichment.RosterCandidate, 0, len(existing))
	for _, m := range existing {
		candidates = append(candidates, enrichment.RosterCandidate{PlayerID: m.Player.ID, Nickname: m.Player.Nickname})
	}
	names := make([]string, len(roster.Players))
	for i, p := range roster.Players {
		names[i] = p.Nickname
	}
	matched, _ := enrichment.MatchRoster(candidates, names)
	for _, pair := range matched {
		for _, p := range roster.Players {
			if p.Nickname == pair.ExternalName {
				if _, err := s.Players.SavePlayerIdentity(ctx, pair.PlayerID, providerSourcePandaScore, p.ExternalID, p.Nickname, string(pair.Confidence)); err != nil {
					return false, err
				}
			}
		}
	}
	members := make([]competition.RosterMember, 0, len(roster.Players))
	for i, reported := range roster.Players {
		saved, err := s.Players.SavePlayer(ctx, game, providerSourcePandaScore, reported.ExternalID, competition.Player{
			Nickname: reported.Nickname, FullName: reported.FullName,
			Nationality: reported.Nationality, ImageURL: reported.ImageURL,
		})
		if err != nil {
			return false, err
		}
		members = append(members, competition.RosterMember{Player: saved, Position: i + 1, Role: reported.Role})
	}
	return s.Players.ObserveProviderRoster(ctx, team.ID, members)
}

// providerSourcePandaScore is the feed key players are first created under.
// It matches the provider name CompetitionRepository stores for teams and
// matches, so a player's origin reads the same as everything else from that
// feed.
const providerSourcePandaScore = "PANDASCORE"

// pairWithHLTV resolves HLTV's roster nicknames to the players just stored,
// one team at a time. Counter-Strike only: HLTV ranks nothing else, so asking
// it about a Dota 2 roster could only produce a wrong answer — the same rule
// TeamMatchService.EnsureRequests applies to teams.
func (s *RosterSync) pairWithHLTV(ctx context.Context, game competition.GameCode, teamIDs []common.TeamID) error {
	if game != competition.GameCS2 || s.Rankings == nil || len(teamIDs) == 0 {
		return nil
	}
	rankings, err := s.Rankings.FindRankings(ctx, teamIDs, enrichment.SourceHLTV)
	if err != nil {
		return err
	}
	matchedTotal, unmatchedTotal := 0, 0
	for _, teamID := range teamIDs {
		ranking, ok := rankings[teamID]
		if !ok || len(ranking.Roster) == 0 {
			continue // HLTV does not rank this team, so it reports no roster
		}
		roster, err := s.Players.Roster(ctx, teamID)
		if err != nil {
			return err
		}
		candidates := make([]enrichment.RosterCandidate, 0, len(roster))
		for _, member := range roster {
			candidates = append(candidates, enrichment.RosterCandidate{
				PlayerID: member.Player.ID, Nickname: member.Player.Nickname,
			})
		}
		matched, unmatched := enrichment.MatchRoster(candidates, ranking.Roster)
		for _, pair := range matched {
			claimed, err := s.Players.SavePlayerIdentity(ctx, pair.PlayerID, string(enrichment.SourceHLTV),
				enrichment.NormalizeNickname(pair.ExternalName), pair.ExternalName, string(pair.Confidence))
			if err != nil {
				return err
			}
			if !claimed {
				// A namesake elsewhere already holds this nickname; leaving
				// it unresolved is the only answer that can't be wrong.
				unmatchedTotal++
				continue
			}
			matchedTotal++
		}
		unmatchedTotal += len(unmatched)
	}
	s.Log.Info("hltv rosters paired", "teams", len(teamIDs), "matched", matchedTotal, "unmatched", unmatchedTotal)
	return nil
}

func (s *RosterSync) observeStore(start time.Time, resultErr *error, applied *bool, count int) {
	if s.Metrics == nil {
		return
	}
	result := "success"
	if !*applied {
		result = "deferred"
		count = 0
	}
	if *resultErr != nil {
		result = "error"
		count = 0
	}
	s.Metrics.RecordBusiness("roster_store", result, time.Since(start), count)
}

func validRosterPlayers(players []competition.ProviderPlayer) bool {
	seen := make(map[string]bool, len(players))
	for _, player := range players {
		id := strings.TrimSpace(player.ExternalID)
		if id == "" || seen[id] || strings.TrimSpace(player.Nickname) == "" {
			return false
		}
		seen[id] = true
	}
	return true
}

func rosterResponseCounts(byExternalID map[string]competition.Team, rosters []competition.ProviderRoster) (counts map[string]int, duplicate, missing int) {
	counts = map[string]int{}
	for _, roster := range rosters {
		counts[roster.ExternalTeamID]++
	}

	for id := range byExternalID {
		switch counts[id] {
		case 0:
			missing++
		case 1:
		default:
			duplicate++
		}
	}
	return counts, duplicate, missing
}
