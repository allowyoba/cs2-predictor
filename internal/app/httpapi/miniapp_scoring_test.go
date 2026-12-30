package httpapi

import (
	"slices"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

func TestPollScoringUsesPublishedRules(t *testing.T) {
	for _, tc := range []struct {
		mode   competition.PointsMode
		kind   competition.SeriesKind
		n      int
		label  string
		awards []int
	}{
		{competition.PointsSeries, competition.BestOf, 5, "BO5", []int{5, 3, 1, 0}},
		{competition.PointsSeries, competition.BestOf, 3, "BO3", []int{3, 1, 0}},
		{competition.PointsSeries, competition.FixedMaps, 2, "BO2", []int{2, 0}},
		{competition.PointsSeries, competition.BestOf, 1, "BO1", []int{2, 0}},
		{competition.PointsSeries, competition.FirstTo, 3, "FT3", []int{3, 1, 0}},
		{competition.PointsCurrent, competition.BestOf, 5, "BO5", []int{3, 1, 0}},
		{competition.PointsCurrent, competition.BestOf, 1, "BO1", []int{1, 0}},
		{competition.PointsDistance, competition.BestOf, 5, "BO5", []int{3}},
		{competition.PointsExact, competition.BestOf, 3, "BO3", []int{2, 0}},
	} {
		got := pollScoring(tc.mode, competition.SeriesFormat{Kind: tc.kind, Size: tc.n})
		if got == nil || got.Mode != tc.mode || got.Series != tc.label || !slices.Equal(got.Awards, tc.awards) {
			t.Errorf("%s %s: got %+v", tc.label, tc.mode, got)
		}
	}
	if pollScoring(competition.PointsSeries, competition.SeriesFormat{Kind: "unknown", Size: 3}) != nil ||
		pollScoring("unknown", competition.SeriesFormat{Kind: competition.BestOf, Size: 3}) != nil || pollScoring(competition.PointsCurrent, competition.SeriesFormat{}) != nil {
		t.Fatal("invented scoring rules")
	}
}
