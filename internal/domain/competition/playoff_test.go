package competition

import "testing"

func TestPlayoffRoundClassification(t *testing.T) {
	for _, c := range []struct {
		stage, name, want string
		slot              int
	}{
		{"Playoffs", "Grand Final: A vs B", "grand_final", 0},
		{"Playoff", "Lower bracket final: A vs B", "lower_final", 0},
		{"Playoffs", "Upper bracket semifinal 1: A vs B", "upper_semifinal", 1},
		{"Playoffs", "Quarterfinal 2: A vs B", "quarterfinal", 2},
		{"Playoffs", "Round 3 match 4: A vs B", "round_3", 4},
		{"Playoffs", "Lower bracket round 1 match 3: A vs B", "lower_round_1", 3},
		{"Playoffs", "Round of 16: A vs B", "round_of_16", 0},
		{"Playoffs", "3rd place: A vs B", "third_place", 0},
		{"Playoffs", "3rd place decider: A vs B", "third_place", 0},
		{"Playoffs", "Third place match: A vs B", "third_place", 0},
		{"Playoffs", "3rd place match: A vs B", "third_place", 0},
		{"Playoffs", "5th place decider: A vs B", "fifth_place", 0},
		{"Playoffs", "6th place decider: A vs B", "sixth_place", 0},
		{"Playoffs", "5th-6th place decider: A vs B", "fifth_sixth_place", 0},
		{"Playoffs", "Upper bracket quarterfinal4: A vs B", "upper_quarterfinal", 4},
		{"Playoffs", "Upper bracket quarterfinal 1 match 3: A vs B", "upper_quarterfinal", 3},
		{"Playoffs", "A vs B", "", 0},
		{"Playoffs", "Team quarterfinal4: A vs B", "", 0},
		{"Playoffs", "Upper bracket 3rd place: A vs B", "", 0},
		{"Grand-Final", "", "grand_final", 0},
		{"Semi Finals", "A vs B", "semifinal", 0},
		{"Groups", "Grand Final: A vs B", "", 0},
		{"Playoffs", "Not a semifinal: A vs B", "", 0},
		{"Playoffs", "Grand Final Gaming vs B", "", 0},
		{"Playoffs", "Lower bracket grand final: A vs B", "", 0},
		{"Playoffs", "Grand Final", "", 0},
	} {
		got := ParsePlayoffRound(c.stage, c.name)
		if got.Code != c.want || got.Slot != c.slot {
			t.Fatalf("round %q %q: %+v", c.stage, c.name, got)
		}
	}
}
