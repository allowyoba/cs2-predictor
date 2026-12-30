package competition

import (
	"cybersport-predictor/internal/platform/common"
	"testing"
)

func TestInTeamOrderDoesNotMutateFixture(t *testing.T) {
	a, b := &Team{ID: common.NewTeamID()}, &Team{ID: common.NewTeamID()}
	fixture := Match{FirstTeam: a, SecondTeam: b, Score: &MatchScore{First: 2, Second: 1}, Maps: []MapScore{{First: 13, Second: 7}}}
	ordered, ok := fixture.InTeamOrder(b.ID, a.ID)
	if !ok || ordered.FirstTeam.ID != b.ID || ordered.Score.First != 1 || ordered.Maps[0].First != 7 {
		t.Fatal("sides were not aligned")
	}
	if fixture.Score.First != 2 || fixture.Maps[0].First != 13 {
		t.Fatal("source fixture mutated")
	}
	if _, ok := fixture.InTeamOrder(common.NewTeamID(), a.ID); ok {
		t.Fatal("changed participants accepted")
	}
}
