package competition

import (
	"regexp"
	"strconv"
	"strings"
)

// Round is separate from the provider's tournament stage, shared by many matches.
type PlayoffRound struct {
	Code string
	Slot int
}

var roundLabel = regexp.MustCompile(`^(?:(upper|lower) bracket )?(grand final|quarterfinals?|semifinals?|finals?|round of (?:16|32|64)|round [1-9][0-9]?|third place|3rd place|third place decider)(?: (?:match )?([1-9][0-9]?))?$`)

// Only the prefix of a match title in a playoff stage can identify a round.
func ParsePlayoffRound(stage, name string) PlayoffRound {
	normalize := func(v string) string {
		return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(v), "-", " ")), " ")
	}
	label := normalize(stage)
	if label == "playoffs" || label == "playoff" {
		prefix, _, ok := strings.Cut(name, ":")
		if !ok {
			return PlayoffRound{}
		}
		label = normalize(prefix)
	}
	label = strings.NewReplacer("quarter final", "quarterfinal", "semi final", "semifinal", "grandfinal", "grand final").Replace(label)
	parts := roundLabel.FindStringSubmatch(label)
	if parts == nil {
		return PlayoffRound{}
	}
	round := strings.TrimSuffix(parts[2], "s")
	if round == "3rd place" || round == "third place decider" {
		round = "third place"
	}
	if parts[1] != "" {
		if round == "grand final" || round == "third place" {
			return PlayoffRound{}
		}
		round = parts[1] + " " + round
	}
	slot, _ := strconv.Atoi(parts[3])
	return PlayoffRound{Code: strings.ReplaceAll(round, " ", "_"), Slot: slot}
}

// PlayoffReference binds a provider's round to each external identifier.
type PlayoffReference struct {
	Game                GameCode
	Event, Stage, Match string
	Round               PlayoffRound
}
