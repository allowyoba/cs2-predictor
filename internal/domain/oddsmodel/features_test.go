package oddsmodel

import (
	"math"
	"testing"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/platform/common"
)

func TestPrematchFeaturesRequireEvidenceBeforeCutoff(t *testing.T) {
	m := Match{ID: common.NewMatchID(), First: common.NewTeamID(), StartedAt: time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)}
	at := m.StartedAt.Add(-PrematchHorizon)
	src := enrichment.SourceValveVRS
	old := RankObservation{Source: src, Rank: 4, Published: at.Add(-time.Hour), Observed: at.Add(-time.Minute)}
	e := PrematchEvidence{Ranks: map[common.TeamID][]RankObservation{}, Venues: map[common.MatchID][]VenueObservation{}}
	for _, tc := range []struct {
		when, published time.Time
		rank, want      int
	}{
		{at, at.Add(-time.Hour), 1, 4},
		{at.Add(-time.Second), at.Add(-time.Hour), 1, 1},
		{at.Add(-time.Second), at.Add(-time.Hour), 0, 0},
		{at.Add(-time.Second), at, 1, 0},
		{at.Add(-time.Second), at.AddDate(0, 0, -31), 2, 0},
		{old.Observed, old.Published, 2, 0},
	} {
		e.Ranks[m.First] = []RankObservation{{Source: src, Observed: tc.when, Published: tc.published, Rank: tc.rank}, old}
		if got := e.rank(m.First, src, at); got != tc.want {
			t.Fatalf("rank %d want %d", got, tc.want)
		}
	}
	for _, venue := range []string{"online/offline", "invalid", "offline", "online"} {
		e.Venues[m.ID] = []VenueObservation{{Observed: at.Add(-time.Second), Venue: "online"}, {Observed: at.Add(-time.Second), Venue: venue}, {Observed: at, Venue: "offline"}}
		if (e.venue(m) == "online") != (venue == "online") {
			t.Fatal("accepted uncertain venue or used later data")
		}
	}
}

func TestPrematchFeatureHoldoutUsesSameMatches(t *testing.T) {
	first, second, one, two := common.NewTeamID(), common.NewTeamID(), common.NewTeamID(), common.NewTeamID()
	start := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	format := competition.SeriesFormat{Kind: competition.BestOf, Size: 3}
	e := PrematchEvidence{Ranks: map[common.TeamID][]RankObservation{}, Venues: map[common.MatchID][]VenueObservation{}}
	for team, rank := range map[common.TeamID]int{one: 1, two: 9} {
		e.Ranks[team] = []RankObservation{{Source: enrichment.SourceValveVRS, Rank: rank, Published: start.AddDate(0, 0, -7), Observed: start.AddDate(0, 0, -6)}}
	}
	var history []Match
	add := func(a, b common.TeamID, at time.Time) {
		m := Match{ID: common.NewMatchID(), First: a, Second: b, StartedAt: at, AvailableAt: at.Add(time.Hour), Format: format, Final: competition.MatchScore{First: 2, Second: 1}}
		e.Venues[m.ID] = []VenueObservation{{Observed: at.Add(-time.Hour), Venue: "offline"}}
		history = append(history, m)
	}
	for i := 1; i <= 5; i++ {
		add(first, one, start.AddDate(0, 0, -i))
		add(second, two, start.AddDate(0, 0, -i))
	}
	add(first, second, start)
	add(first, second, start.Add(5*time.Minute))
	add(first, second, start.Add(48*time.Hour))
	target := history[len(history)-1]
	if p := e.opponentSignal(history, target, enrichment.SourceValveVRS); math.Abs(p-.9) > 1e-8 {
		t.Fatal("incorrect opponent difficulty")
	}
	delete(e.Venues, target.ID)
	out := AuditFeatures(history, start, competition.GameCS2, e)
	if out.Predicted != 3 || out.Eligible != 3 || len(out.Comparisons) != 3 {
		t.Fatal("invalid baseline")
	}
	vrs, hltv, venue := out.Comparisons[0], out.Comparisons[1], out.Comparisons[2]
	if vrs.Count != 3 || vrs.Days != 2 || vrs.Candidate.LogLoss >= vrs.Baseline.LogLoss || vrs.Candidate.Brier >= vrs.Baseline.Brier {
		t.Fatal("ranking contribution")
	}
	if hltv.Count != 0 || hltv.Candidate != nil || hltv.Baseline != nil || venue.Count != 2 || venue.Days != 1 {
		t.Fatal("unobserved signal has a score")
	}
	empty := AuditFeatures(history, start, competition.GameCS2, PrematchEvidence{})
	for _, item := range empty.Comparisons {
		if item.Count != 0 || item.Baseline != nil || item.Candidate != nil {
			t.Fatal("missing feature counted")
		}
	}
	for i := range history {
		history[i].AvailableAt = start.Add(72 * time.Hour)
	}
	if e.opponentSignal(history, target, enrichment.SourceValveVRS) != 0 {
		t.Fatal("prior scores not available at forecast time")
	}
}

func TestPairedLossResamplesWholeDays(t *testing.T) {
	m := Match{StartedAt: time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC),
		Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 1},
		Final:  competition.MatchScore{First: 1},
	}
	var empty FeatureComparison
	empty.observe(m, .5, 0)
	empty.summarize()
	if empty.Paired != nil {
		t.Fatal("no evidence must not produce statistics")
	}
	var one FeatureComparison
	one.observe(m, .5, .9)
	one.summarize()
	if one.Paired == nil || one.Paired.ImprovedDays != 1 || one.Paired.Interval != nil {
		t.Fatal("one day cannot establish a day interval")
	}

	var s FeatureComparison
	s.observe(m, .5, .9)
	m.StartedAt = m.StartedAt.In(time.FixedZone("local", 3*3600))
	s.observe(m, .5, .9)
	m.StartedAt = m.StartedAt.Add(time.Hour)
	s.observe(m, .5, .1)
	s.summarize()
	if s.Days != 2 || s.Count != 3 || s.Paired == nil || s.Paired.ImprovedDays != 1 || s.Paired.Interval == nil {
		t.Fatal("expected a paired comparison over two UTC days")
	}
	p := s.Paired
	if math.Abs(p.Mean.LogLoss-(2*math.Log(.5/.58)+math.Log(.5/.42))/3) > 1e-10 ||
		math.Abs(p.Mean.Brier-(2*2*.42*.42+2*.58*.58)/3+.5) > 1e-10 {
		t.Fatal("the estimate should be weighted by matches")
	}
	for i, probability := range []float64{.58, .42} {
		if math.Abs(p.Interval.LogLoss[i]-math.Log(.5/probability)) > 1e-10 ||
			math.Abs(p.Interval.Brier[i]-(2*(1-probability)*(1-probability)-.5)) > 1e-10 {
			t.Fatal("interval endpoints should reflect the two day clusters")
		}
	}
}

func TestDayIntervalKeepsWithinDayCorrelation(t *testing.T) {
	days := []dayLoss{{n: 2, total: FeatureLoss{LogLoss: -1, Brier: .5}},
		{n: 9, total: FeatureLoss{LogLoss: -4.5, Brier: 2.25}}}
	i := dayInterval(days)
	if i.LogLoss != [2]float64{-.5, -.5} || i.Brier != [2]float64{.25, .25} || *i != *dayInterval(days) {
		t.Fatal("resampling changed a constant daily mean")
	}
}
