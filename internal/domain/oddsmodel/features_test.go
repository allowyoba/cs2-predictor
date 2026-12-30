package oddsmodel

import (
	"math"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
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
		if (e.venue(m, at) == "online") != (venue == "online") {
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
	if p := e.opponentSignal(history, target, enrichment.SourceValveVRS, TrainingCutoff(prematchTime(target))); math.Abs(p-.9) > 1e-8 {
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
	event := common.NewEventID()
	a, b := history[len(history)-3], history[len(history)-2]
	polls := map[common.MatchID]PollTime{
		a.ID:      {CreatedAt: start.Add(-2 * time.Hour), EventID: event, PublicationTimeKnown: true},
		b.ID:      {CreatedAt: start.Add(-10 * time.Minute), EventID: event},
		target.ID: {CreatedAt: target.StartedAt, EventID: common.NewEventID()},
	}
	polled := AuditPollFeatures(history, start, competition.GameCS2, e, polls)
	if polled.Eligible != 2 || polled.Predicted != 2 || polled.Polls == nil ||
		polled.Polls.WithPublicationTime != 1 || polled.Polls.WithoutPublicationTime != 1 || polled.Polls.EarlierHour != 1 {
		t.Fatal("wrong poll cohort or cutoff")
	}
	if polled.Polls.Tournaments != 1 || polled.Polls.VenueKnown != 1 {
		t.Fatal("wrong tournament or venue coverage")
	}
	if r := polled.Comparisons[0]; r.Count != 2 || r.Days != 1 || r.Tournaments != 1 {
		t.Fatal("polls in one tournament counted as independent tournaments")
	}
	if v := polled.Comparisons[2]; v.Count != 1 || v.Tournaments != 1 {
		t.Fatal("venue first seen after poll creation must not be used")
	}
	for _, archive := range []map[common.MatchID]PollTime{nil, {}} {
		none := AuditPollFeatures(history, start, competition.GameCS2, e, archive)
		if none.Polls == nil || none.Eligible != 0 || none.Predicted != 0 || none.Comparisons[0].Paired != nil {
			t.Fatal("absence of polls must not imply a T-15 replay")
		}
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
	if e.opponentSignal(history, target, enrichment.SourceValveVRS, TrainingCutoff(prematchTime(target))) != 0 {
		t.Fatal("prior scores not available at forecast time")
	}
}

func TestPairedLossResamplesWholeDays(t *testing.T) {
	m := Match{StartedAt: time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC),
		Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 1},
		Final:  competition.MatchScore{First: 1},
	}
	var empty FeatureComparison
	empty.observe(m, .5, 0, common.EventID{})
	empty.summarize()
	if empty.Paired != nil {
		t.Fatal("no evidence must not produce statistics")
	}
	var one FeatureComparison
	one.observe(m, .5, .9, common.EventID{})
	one.summarize()
	if one.Paired == nil || one.Paired.ImprovedDays != 1 || one.Paired.Interval != nil {
		t.Fatal("one day cannot establish a day interval")
	}

	var s FeatureComparison
	s.observe(m, .5, .9, common.EventID{})
	m.StartedAt = m.StartedAt.In(time.FixedZone("local", 3*3600))
	s.observe(m, .5, .9, common.EventID{})
	m.StartedAt = m.StartedAt.Add(time.Hour)
	s.observe(m, .5, .1, common.EventID{})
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

func TestPollAuditTrainsAtCreationAndKeepsKickoffDates(t *testing.T) {
	start := time.Date(2026, 12, 11, 0, 45, 0, 0, time.UTC)
	created := start.Add(-time.Hour)
	cutoff := TrainingCutoff(created)
	format := competition.SeriesFormat{Kind: competition.BestOf, Size: 3}
	first, second, other := common.NewTeamID(), common.NewTeamID(), common.NewTeamID()
	var history []Match
	for i := 1; i <= 5; i++ {
		at := start.AddDate(0, 0, -i)
		for _, id := range []common.TeamID{first, second} {
			history = append(history, Match{ID: common.NewMatchID(), First: id, Second: other, Format: format,
				StartedAt: at, AvailableAt: at.Add(time.Hour), Final: competition.MatchScore{First: 2}})
		}
	}
	target := Match{ID: common.NewMatchID(), First: first, Second: second, Format: format,
		StartedAt: start, AvailableAt: start.Add(time.Hour), Final: competition.MatchScore{First: 2}}
	history = append(history, target)
	polls := map[common.MatchID]PollTime{target.ID: {CreatedAt: created, EventID: common.NewEventID()}}
	for _, when := range []time.Time{cutoff, cutoff.Add(time.Minute), cutoff.Add(-time.Second)} {
		history[0].AvailableAt = when
		got := AuditPollFeatures(history, start, competition.GameCS2, PrematchEvidence{}, polls)
		if got.Eligible != 1 || (got.Predicted == 1) != when.Before(cutoff) || got.Polls.EarlierHour != 1 {
			t.Fatal("training used a result outside the poll's training hour")
		}
		original := AuditFeatures(history, start, competition.GameCS2, PrematchEvidence{})
		if original.Polls != nil || original.Eligible != 1 || original.Predicted != 1 {
			t.Fatal("standard T-15 audit changed")
		}
	}
}

func TestOpponentRatingExcludesResultsLearnedAfterThePoll(t *testing.T) {
	start := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	created := start.Add(-6 * time.Hour)
	m := Match{First: common.NewTeamID(), Second: common.NewTeamID(), StartedAt: start}
	src := enrichment.SourceValveVRS
	e := PrematchEvidence{Ranks: make(map[common.TeamID][]RankObservation)}
	var history []Match
	for i, id := range []common.TeamID{m.First, m.Second} {
		other := common.NewTeamID()
		earlier := created.AddDate(0, 0, -1)
		e.Ranks[other] = []RankObservation{{Source: src, Rank: i + 1, Observed: earlier, Published: earlier}}
		history = append(history, Match{First: id, Second: other, StartedAt: created.Add(-time.Hour), AvailableAt: created,
			Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 1}, Final: competition.MatchScore{First: 1}})
	}
	if e.opponentSignal(history, m, src, TrainingCutoff(created)) != 0 {
		t.Fatal("result at the poll cutoff used too early")
	}
	if e.opponentSignal(history, m, src, TrainingCutoff(prematchTime(m))) == 0 {
		t.Fatal("known results missing from the later replay")
	}
}
