package shadow

import (
	"encoding/json"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

func TestSetEvidence(t *testing.T) {
	const slots = `{"slots":[{"entrant":{"id":2},"standing":{"stats":{"score":{"value":0}}}},{"entrant":{"id":1},"standing":{"stats":{"score":{"value":2}}}}],"games":`
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	for _, tc := range []struct {
		games string
		want  bool
	}{
		{`[{"id":11,"orderNum":1,"winnerId":1},{"id":12,"orderNum":2,"winnerId":1}]`, true},
		{`[]`, false},
		{`[{"id":11,"orderNum":1,"winnerId":1},{"id":11,"orderNum":2,"winnerId":1}]`, false},
		{`[{"id":11,"orderNum":1,"winnerId":1},{"id":12,"orderNum":2,"winnerId":2}]`, false},
	} {
		var s setEvidence
		if err := json.Unmarshal([]byte(slots+tc.games+"}"), &s); err != nil {
			t.Fatal(err)
		}
		if s.matches([2]int64{1, 2}, format, competition.MatchScore{First: 2}) != tc.want {
			t.Fatal("incorrect map agreement")
		}
	}
}
