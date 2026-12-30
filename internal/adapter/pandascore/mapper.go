package pandascore

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// idNamespace prefixes the deterministic-UUID seed for non-CS2 games only —
// CS2's "pandascore:event:<id>" etc. must never change, or every already-
// synced CS2 event/team/match would get a new UUID on the next sync,
// silently orphaning every existing subscription/history row that
// references the old one. A new game just gets its own namespaced prefix.
func idNamespace(game competition.GameCode) string {
	if game == competition.GameCS2 {
		return "pandascore:"
	}
	return "pandascore:" + string(game) + ":"
}

func mapEvent(dto seriesDTO, game competition.GameCode, now time.Time) competition.Event {
	name := seriesDisplayName(dto)

	var status competition.EventStatus
	switch {
	case dto.Status != nil && strings.EqualFold(*dto.Status, "finished"):
		status = competition.EventFinished
	case dto.Status != nil && strings.EqualFold(*dto.Status, "running"):
		status = competition.EventRunning
	case dto.Status != nil && (strings.EqualFold(*dto.Status, "canceled") || strings.EqualFold(*dto.Status, "cancelled")):
		status = competition.EventCancelled
	case dto.EndAt != nil && dto.EndAt.Before(now):
		status = competition.EventFinished
	case dto.BeginAt != nil && dto.BeginAt.Before(now):
		status = competition.EventRunning
	default:
		status = competition.EventUpcoming
	}

	return competition.Event{
		ID:         common.EventID{Value: common.NameUUID(idNamespace(game) + "event:" + strconv.FormatInt(dto.ID, 10))},
		Game:       game,
		Name:       name,
		ExternalID: strconv.FormatInt(dto.ID, 10),
		Status:     status,
		StartsAt:   dto.BeginAt,
		EndsAt:     dto.EndAt,
		Provider:   "PANDASCORE",
		Tier:       mapTier(dto.Tier),
	}
}

func seriesDisplayName(dto seriesDTO) string {
	core := strings.TrimSpace(dto.FullName)
	if core == "" {
		core = strings.TrimSpace(dto.Name)
	}
	if core == "" {
		core = "PandaScore series " + strconv.FormatInt(dto.ID, 10)
	}

	var yearPart string
	if dto.Year != nil {
		if year := strconv.Itoa(*dto.Year); !strings.Contains(core, year) {
			yearPart = year
		}
	}

	// A distinct league (not already folded into core, e.g. core="Cologne"
	// vs league="IEM") reads naturally as a prefix: "IEM 2027 Cologne".
	// Without one, core already carries that branding itself (e.g. core=
	// "IEM Cologne"), so the year just appends instead: "IEM Cologne 2027".
	league := strings.TrimSpace(dto.League.Name)
	if league != "" && !strings.Contains(strings.ToLower(core), strings.ToLower(league)) {
		return strings.Join(nonEmpty(league, yearPart, core), " ")
	}
	return strings.Join(nonEmpty(core, yearPart), " ")
}

// nonEmpty returns ss with empty strings dropped, preserving order.
func nonEmpty(ss ...string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func tierRank(t competition.EventTier) int {
	switch t {
	case competition.TierS:
		return 6
	case competition.TierA:
		return 5
	case competition.TierB:
		return 4
	case competition.TierC:
		return 3
	case competition.TierD:
		return 2
	case competition.TierUnranked:
		return 1
	default:
		return 0
	}
}

func betterTier(a, b competition.EventTier) competition.EventTier {
	if tierRank(b) > tierRank(a) {
		return b
	}
	return a
}

func earlierTime(a, b *time.Time) *time.Time {
	if a == nil {
		return b
	}
	if b == nil || a.Before(*b) {
		return a
	}
	return b
}

func laterTime(a, b *time.Time) *time.Time {
	if a == nil {
		return b
	}
	if b == nil || a.After(*b) {
		return a
	}
	return b
}

// mapTier normalizes PandaScore's "tier" attribute ("s", "a", "b", "c", "d",
// "unranked", or absent) to our own EventTier — an unrecognized or missing
// value maps to TierUnknown rather than TierUnranked, so it's distinguishable
// from a provider that explicitly reported "unranked".
func mapTier(tier *string) competition.EventTier {
	if tier == nil {
		return competition.TierUnknown
	}
	switch competition.EventTier(strings.ToLower(*tier)) {
	case competition.TierS, competition.TierA, competition.TierB, competition.TierC, competition.TierD, competition.TierUnranked:
		return competition.EventTier(strings.ToLower(*tier))
	default:
		return competition.TierUnknown
	}
}

func mapTeam(dto namedDTO, game competition.GameCode) competition.Team {
	return competition.Team{
		ID:         common.TeamID{Value: common.NameUUID(idNamespace(game) + "team:" + strconv.FormatInt(dto.ID, 10))},
		Name:       dto.Name,
		ExternalID: strconv.FormatInt(dto.ID, 10),
		Location:   strings.ToUpper(strings.TrimSpace(dto.Location)),
		LogoURL:    strings.TrimSpace(dto.ImageURL),
	}
}

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func mapMatch(dto matchDTO, game competition.GameCode) competition.Match {
	var opponents []namedDTO
	for _, o := range dto.Opponents {
		if o.Opponent != nil {
			opponents = append(opponents, *o.Opponent)
			if len(opponents) == 2 {
				break
			}
		}
	}
	// PandaScore's own opponents[] order isn't guaranteed stable across
	// two fetches of the same match (confirmed in production — repeated
	// incidents where a poll built from one fetch's order scored wrong
	// against a later fetch's opposite order). Sorting by the teams' own
	// (stable, provider-assigned) ids makes FirstTeam/SecondTeam a pure
	// function of team identity, never of API response order, so the same
	// two teams always map to the same First/Second regardless of how
	// PandaScore happened to order them this time. This doesn't matter
	// which team ends up "first" — nothing depends on that — only that it
	// never changes for a given pair.
	if len(opponents) == 2 && opponents[0].ID > opponents[1].ID {
		opponents[0], opponents[1] = opponents[1], opponents[0]
	}

	var first, second *competition.Team
	if len(opponents) >= 1 {
		t := mapTeam(opponents[0], game)
		first = &t
	}
	if len(opponents) >= 2 {
		t := mapTeam(opponents[1], game)
		second = &t
	}

	var status competition.MatchStatus
	switch {
	case dto.Forfeit:
		status = competition.MatchForfeit
	case strings.EqualFold(dto.Status, "running"):
		status = competition.MatchRunning
	case strings.EqualFold(dto.Status, "finished"):
		status = competition.MatchFinished
	case strings.EqualFold(dto.Status, "canceled") || strings.EqualFold(dto.Status, "cancelled"):
		status = competition.MatchCancelled
	case strings.EqualFold(dto.Status, "postponed"):
		status = competition.MatchPostponed
	default:
		status = competition.MatchNotStarted
	}

	scheduledAt := dto.ScheduledAt
	if scheduledAt == nil && status == competition.MatchNotStarted {
		scheduledAt = dto.BeginAt
	}

	var actualStartedAt *time.Time
	if status == competition.MatchRunning || status == competition.MatchFinished {
		actualStartedAt = dto.BeginAt
	}

	n := 1
	if dto.NumberOfGames != nil && *dto.NumberOfGames > 0 {
		n = *dto.NumberOfGames
	}
	kind := competition.BestOf
	if dto.MatchType != nil && *dto.MatchType == "first_to" {
		kind = competition.FirstTo
	} else if n%2 == 0 {
		kind = competition.FixedMaps
	}
	format, _ := competition.NewSeriesFormat(kind, n)

	var venue string
	var round competition.PlayoffRound
	var stage, stageExternalID *string
	if dto.Tournament != nil {
		s := dto.Tournament.Name
		switch dto.Tournament.Type {
		case "online", "offline", "online/offline":
			venue = dto.Tournament.Type
		}
		name := ""
		if dto.Name != nil {
			name = *dto.Name
		}
		round = competition.ParsePlayoffRound(s, name)
		stage = &s
		id := strconv.FormatInt(dto.Tournament.ID, 10)
		stageExternalID = &id
	}

	var finishedAt *time.Time
	if status == competition.MatchFinished && dto.EndAt != nil && (dto.BeginAt == nil || dto.EndAt.After(*dto.BeginAt)) {
		finishedAt = dto.EndAt
	}
	m := competition.Match{
		ID:              common.MatchID{Value: common.NameUUID(idNamespace(game) + "match:" + strconv.FormatInt(dto.ID, 10))},
		EventID:         common.EventID{Value: common.NameUUID(fmt.Sprintf("%sevent:%d", idNamespace(game), dto.Serie.ID))},
		ExternalID:      strconv.FormatInt(dto.ID, 10),
		FirstTeam:       first,
		SecondTeam:      second,
		Stage:           stage,
		Round:           round,
		TournamentVenue: venue,
		ScheduledAt:     scheduledAt,
		ActualStartedAt: actualStartedAt,
		FinishedAt:      finishedAt,
		Status:          status,
		Format:          format,
		Score:           finalSeriesScore(dto, opponents, format),
		StageExternalID: stageExternalID,
		Streams:         mapStreams(dto.StreamsList),
	}
	if game == competition.GameDota2 && status == competition.MatchFinished && m.Score != nil {
		m.GameResults = dotaGames(dto, m)
	}
	return m
}

func finalSeriesScore(dto matchDTO, opponents []namedDTO, format competition.SeriesFormat) *competition.MatchScore {
	if dto.Status != "finished" || len(opponents) != 2 || opponents[0].ID == opponents[1].ID {
		return nil
	}
	first, firstOK := resultFor(dto.Results, opponents[0].ID)
	second, secondOK := resultFor(dto.Results, opponents[1].ID)
	if !firstOK || !secondOK {
		return nil
	}
	score := competition.MatchScore{First: first, Second: second}
	if !dto.Forfeit && !format.IsFinalScore(score) {
		return nil
	}
	return &score
}

// A missing score is distinct from an explicit zero on a completed map or series.
func resultFor(results []resultDTO, id int64) (int, bool) {
	if id <= 0 {
		return 0, false
	}
	var score *int
	for _, row := range results {
		if row.TeamID != id {
			continue
		}
		if row.Score == nil || *row.Score < 0 || score != nil && *row.Score != *score {
			return 0, false
		}
		score = row.Score
	}
	if score == nil {
		return 0, false
	}
	return *score, true
}

// mapStreams keeps only entries with a usable http(s) link: PandaScore has
// been observed listing a language slot with an empty raw_url, and anything
// Telegram won't accept as an href would make the whole message fail to
// send, not just lose one link.
func mapStreams(dtos []streamDTO) []competition.Stream {
	var out []competition.Stream
	for _, s := range dtos {
		raw := strings.TrimSpace(s.RawURL)
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			continue
		}
		out = append(out, competition.Stream{
			Language: strings.TrimSpace(s.Language),
			URL:      raw,
			Main:     s.Main,
			Official: s.Official,
		})
	}
	return out
}

// mapRoster turns one team object's inline players into a provider roster.
// Position is the order PandaScore listed them in: it publishes no explicit
// ordering, and the listed order is at least stable between reads, which is
// all a roster display needs.
func mapRoster(dto teamRosterDTO) competition.ProviderRoster {
	roster := competition.ProviderRoster{
		ExternalTeamID: strconv.FormatInt(dto.ID, 10),
		LogoURL:        strings.TrimSpace(dto.ImageURL),
		Location:       strings.ToUpper(strings.TrimSpace(dto.Location)),
	}
	for _, player := range dto.Players {
		if strings.TrimSpace(player.Name) == "" || player.ID <= 0 {
			roster.FilteredPlayers++
			// A player with no nickname can't be searched for or followed,
			// and the nickname is what identifies them across feeds.
			continue
		}
		roster.Players = append(roster.Players, competition.ProviderPlayer{
			ExternalID:  strconv.FormatInt(player.ID, 10),
			Nickname:    strings.TrimSpace(player.Name),
			FullName:    fullName(player),
			Nationality: derefString(player.Nationality),
			ImageURL:    derefString(player.ImageURL),
			Role:        derefString(player.Role),
		})
	}
	return roster
}

func fullName(player playerDTO) string {
	return strings.TrimSpace(strings.Join(strings.Fields(derefString(player.FirstName)+" "+derefString(player.LastName)), " "))
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}
