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

var roundLabel = regexp.MustCompile(`^(?:(upper|lower) bracket )?(grand final|quarterfinals?|semifinals?|finals?|round of (?:16|32|64)|round [1-9][0-9]?|third place)(?: (?:match )?([1-9][0-9]?))?$`)

var roundWords = strings.NewReplacer("quarter final", "quarterfinal", "semi final", "semifinal", "grandfinal", "grand final", "3rd place", "third place")
var quarterSlot = regexp.MustCompile(`^((?:(?:upper|lower) bracket )?quarterfinal)(?: 1 match )?([1-9][0-9]?)$`)

func placementRound(label string) string {
	switch label {
	case "third place match", "third place decider":
		return "third_place"
	case "5th place decider":
		return "fifth_place"
	case "6th place decider":
		return "sixth_place"
	case "5th 6th place decider":
		return "fifth_sixth_place"
	}
	return ""
}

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
	label = roundWords.Replace(label)
	if placement := placementRound(label); placement != "" {
		return PlayoffRound{Code: placement}
	}
	label = quarterSlot.ReplaceAllString(label, "$1 $2")
	parts := roundLabel.FindStringSubmatch(label)
	if parts == nil {
		return PlayoffRound{}
	}
	round := strings.TrimSuffix(parts[2], "s")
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
