package scoring

import (
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestTournamentFinalRequiresStartAndUnambiguousWinner(t *testing.T) {
	now := time.Now()
	deadline := now.Add(time.Hour)
	a := PlayoffTeam{common.NewTeamID(), "A"}
	b := PlayoffTeam{common.NewTeamID(), "B"}
	c := PlayoffTeam{common.NewTeamID(), "C"}
	id := common.NewEventID()
	m := KnockoutMatch{First: a, Second: b, Code: "grand_final", Status: competition.MatchNotStarted}
	if f := TournamentFinal(id, []KnockoutMatch{m}, nil, now, true); f.Key != "" || len(f.Candidates) > 0 {
		t.Fatal("guessed deadline")
	}
	m.Scheduled = &deadline
	old := m
	old.Code = "lower_final"
	old.Status = competition.MatchCancelled
	old.First = c
	f := TournamentFinal(id, []KnockoutMatch{old, m}, nil, now, true)
	if len(f.Candidates) != 2 || f.Accepts(PlayoffChoice{Winner: a.ID, Other: c.ID, Key: f.Key}) {
		t.Fatal("cancelled entrant")
	}
	old.Status = competition.MatchNotStarted
	different := TournamentFinal(id, []KnockoutMatch{m, old}, nil, now, true)
	if different.Key == f.Key || different.Accepts(PlayoffChoice{Winner: a.ID, Other: b.ID, Key: f.Key}) {
		t.Fatal("stale candidate list")
	}
	saved := &SavedFinal{FinalPair: FinalPair{Winner: c, Other: a}, PickedAt: now, Deadline: deadline, Revision: 1}
	m.Result = &competition.MatchScore{First: 3, Second: 1}
	m.Status = competition.MatchFinished
	old.Status = m.Status
	old.Result = m.Result
	grade := func(ms ...KnockoutMatch) *FinalResult {
		return TournamentFinal(id, ms, saved, deadline, false).Result()
	}
	if grade(old) != nil || grade(m, m) != nil {
		t.Fatal("ambiguous or lower final graded")
	}
	if g := grade(m, old); g == nil || g.Finalists != 1 || g.Champion {
		t.Fatal("wrong number of finalists")
	}
	m.Result.Second = 3
	if grade(m) != nil {
		t.Fatal("graded a draw")
	}
	m.Result.Second = 1
	m.Status = competition.MatchForfeit
	if grade(m) != nil {
		t.Fatal("graded a forfeit")
	}
}
