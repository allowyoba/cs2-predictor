package scoring

import (
	"cybersport-predictor/internal/domain/competition"
	"testing"
)

func TestStrictOutcomeMajority(t *testing.T) {
	for _, test := range []struct {
		total, first, second, votes int
		majority                    competition.Outcome
		agree                       bool
	}{
		{5, 3, 1, 3, competition.OutcomeFirst, false},
		{5, 1, 3, 3, competition.OutcomeSecond, false},
		{5, 1, 1, 3, competition.OutcomeDraw, true},
		{6, 3, 2, 0, "", false},
		{3, 1, 1, 0, "", false},
	} {
		got := Consensus(test.total, 1, test.first, test.second, competition.MatchScore{First: 1, Second: 1})
		if got == nil || got.Majority != test.majority || got.Agreed != test.agree || got.Votes != test.votes {
			t.Errorf("majority for %d/%d/%d", test.first, test.second, test.total)
		}
	}
	if Consensus(1, 1, 0, 0, competition.MatchScore{}) != nil || Consensus(2, 0, 1, 1, competition.MatchScore{}) != nil {
		t.Fatal("missing actor or single vote disclosed")
	}
}
