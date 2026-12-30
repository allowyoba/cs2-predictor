package postgres

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// periodClause and userPeriodClause are otherwise only exercised through
// the integration suite (needs Postgres); teamClause's own placeholder
// numbering is worth a pure unit test since it is easy to get wrong when a
// clause is appended after others that already consumed args.
func TestTeamClause_NilOmitsClause(t *testing.T) {
	if got := teamClause(nil, func(any) string { return "$X" }); got != "" {
		t.Fatalf("expected empty clause for nil team, got %q", got)
	}
}

func TestPeriodClause_EventPlusTeam_ArgsOrderedAndNumbered(t *testing.T) {
	team := common.TeamID{Value: uuid.New()}
	period := scoring.ForEvent(common.EventID{Value: uuid.New()}).ForTeam(&team)

	clause, args := periodClause(period, nil)
	if len(args) != 2 {
		t.Fatalf("expected 2 args (event id, team id), got %d: %v", len(args), args)
	}
	if !strings.Contains(clause, "m.event_id = $2") {
		t.Fatalf("expected event clause at $2, got %q", clause)
	}
	if !strings.Contains(clause, "match_team mt") || !strings.Contains(clause, "mt.team_id = $3") {
		t.Fatalf("expected team clause at $3, got %q", clause)
	}
}

func TestUserPeriodClause_EventPlusTeam(t *testing.T) {
	team := common.TeamID{Value: uuid.New()}
	period := scoring.ForEvent(common.EventID{Value: uuid.New()}).ForTeam(&team)

	clause, args := userPeriodClause(period)
	if len(args) != 2 {
		t.Fatalf("expected 2 args, got %d: %v", len(args), args)
	}
	if !strings.Contains(clause, "mt.team_id") {
		t.Fatalf("expected team scoping in user clause, got %q", clause)
	}
}

func TestYearThroughRespectsLocalMonthBoundary(t *testing.T) {
	zone := time.FixedZone("local", 3*60*60)
	period := scoring.YearThrough(2026, time.March)
	clause, args := periodClause(period, zone)
	start := time.Date(2025, time.December, 31, 21, 0, 0, 0, time.UTC)
	end := time.Date(2026, time.March, 31, 21, 0, 0, 0, time.UTC)
	if len(args) != 2 || args[0] != start || args[1] != end || !strings.Contains(clause, "< $3") {
		t.Fatal("wrong cumulative range")
	}
	personal, values := userPeriodClause(period)
	if len(values) != 2 || values[1] != 3 || !strings.Contains(personal, "<= $3") {
		t.Fatal("personal range includes later matches")
	}
	_, year := periodClause(scoring.ForYear(2026), zone)
	if len(year) != 2 || year[1] != start.AddDate(1, 0, 0) {
		t.Fatal("annual range truncated")
	}
}
