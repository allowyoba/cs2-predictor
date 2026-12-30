package oddsmodel

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

type RankObservation struct {
	Source              enrichment.Source
	Observed, Published time.Time
	Rank                int
}

type VenueObservation struct {
	Observed time.Time
	Venue    string
}

type PrematchEvidence struct {
	Ranks  map[common.TeamID][]RankObservation
	Venues map[common.MatchID][]VenueObservation
}

// Preserve the information available at T-15, including withdrawals and corrections.
func (e PrematchEvidence) rank(team common.TeamID, source enrichment.Source, at time.Time) int {
	var last RankObservation
	for _, r := range e.Ranks[team] {
		if r.Source != source || !r.Observed.Before(at) || r.Observed.Before(last.Observed) {
			continue
		}
		if r.Observed.Equal(last.Observed) && (last.Rank != r.Rank || !last.Published.Equal(r.Published)) {
			last.Rank = 0
			continue
		}
		last = r
	}
	if last.Published.After(last.Observed) || last.Published.Before(at.AddDate(0, 0, -30)) || last.Rank < 1 {
		return 0
	}
	return last.Rank
}

func (e PrematchEvidence) venue(m Match, at time.Time) string {
	venue := ""
	for _, v := range e.Venues[m.ID] {
		if v.Observed.IsZero() || !v.Observed.Before(at) {
			continue
		}
		if (v.Venue != "online" && v.Venue != "offline") || (venue != "" && venue != v.Venue) {
			return ""
		}
		venue = v.Venue
	}
	return venue
}

// PollTime is the earliest creation of a published poll with matching participants.
type PollTime struct {
	CreatedAt            time.Time
	EventID              common.EventID
	PublicationTimeKnown bool
}

type PollCoverage struct {
	Tournaments            int `json:"tournaments"`
	VenueKnown             int `json:"with_venue"`
	WithoutPublicationTime int `json:"without_publication_time"`
	WithPublicationTime    int `json:"with_publication_time"`
	EarlierHour            int `json:"earlier_training_hour"`
}

func (c *PollCoverage) record(poll PollTime, m Match, venue string) {
	if poll.PublicationTimeKnown {
		c.WithPublicationTime++
	} else {
		c.WithoutPublicationTime++
	}
	if venue != "" {
		c.VenueKnown++
	}
	if TrainingCutoff(poll.CreatedAt).Before(TrainingCutoff(prematchTime(m))) {
		c.EarlierHour++
	}
}

type FeatureAudit struct {
	Polls       *PollCoverage       `json:"at_poll_creation,omitempty"`
	Version     string              `json:"version"`
	Eligible    int                 `json:"eligible"`
	Predicted   int                 `json:"predicted"`
	Unrecorded  []string            `json:"unrecorded"`
	Comparisons []FeatureComparison `json:"comparisons"`
}

type FeatureComparison struct {
	Tournaments int          `json:"tournaments,omitempty"`
	Feature     string       `json:"feature"`
	Count       int          `json:"count"`
	Days        int          `json:"match_days"`
	Baseline    *FeatureLoss `json:"baseline"`
	Candidate   *FeatureLoss `json:"candidate"`
	Paired      *PairedLoss  `json:"candidate_minus_baseline,omitempty"`
	events      map[common.EventID]struct{}
	clusters    []dayLoss
}

type FeatureLoss struct {
	LogLoss float64 `json:"exact_score_log_loss"`
	Brier   float64 `json:"outcome_brier"`
}

type PairedLoss struct {
	Mean         FeatureLoss   `json:"mean"`
	ImprovedDays int           `json:"days_improving_both"`
	Interval     *LossInterval `json:"bootstrap_95_percent_interval,omitempty"`
}

type LossInterval struct {
	LogLoss [2]float64 `json:"exact_score_log_loss"`
	Brier   [2]float64 `json:"outcome_brier"`
}

type dayLoss struct {
	day   string
	n     int
	total FeatureLoss
}

func (s *FeatureLoss) add(m Match, p float64, n int) FeatureLoss {
	logLoss, brierLoss := forecastLoss(m.Format.PossibleScores(), scoreDistribution(m.Format, p), m.Final)
	s.LogLoss += (logLoss - s.LogLoss) / float64(n)
	s.Brier += (brierLoss - s.Brier) / float64(n)
	return FeatureLoss{LogLoss: logLoss, Brier: brierLoss}
}

func (s *FeatureComparison) observe(m Match, base, signal float64, event common.EventID) {
	if signal <= 0 || signal >= 1 {
		return
	}
	if event != (common.EventID{}) {
		if s.events == nil {
			s.events = make(map[common.EventID]struct{})
		}
		s.events[event] = struct{}{}
	}
	if s.Count == 0 {
		s.Baseline = &FeatureLoss{}
		s.Candidate = &FeatureLoss{}
	}
	s.Count++
	b := s.Baseline.add(m, base, s.Count)
	// Fixed before looking at holdout results. Each signal is tested independently.
	c := s.Candidate.add(m, 0.8*base+0.2*signal, s.Count)
	day := m.StartedAt.UTC().Format(time.DateOnly)
	// replayPrematch visits matches in kickoff order.
	if len(s.clusters) == 0 || s.clusters[len(s.clusters)-1].day != day {
		s.clusters = append(s.clusters, dayLoss{day: day})
	}
	d := &s.clusters[len(s.clusters)-1]
	d.n++
	d.total.LogLoss += c.LogLoss - b.LogLoss
	d.total.Brier += c.Brier - b.Brier
}

func (s *FeatureComparison) summarize() {
	s.Tournaments = len(s.events)
	s.events = nil
	s.Days = len(s.clusters)
	if s.Days == 0 {
		return
	}
	s.Paired = &PairedLoss{Mean: FeatureLoss{
		LogLoss: s.Candidate.LogLoss - s.Baseline.LogLoss,
		Brier:   s.Candidate.Brier - s.Baseline.Brier,
	}}
	for _, d := range s.clusters {
		if d.total.LogLoss < 0 && d.total.Brier < 0 {
			s.Paired.ImprovedDays++
		}
	}
	if s.Days > 1 {
		s.Paired.Interval = dayInterval(s.clusters)
	}
	s.clusters = nil
}

// Resample whole UTC match days, keeping every paired match in the sampled day.
func dayInterval(days []dayLoss) *LossInterval {
	const samples = 2000
	logLoss, brier := make([]float64, samples), make([]float64, samples)
	rng := rand.New(rand.NewPCG(42, 0)) // #nosec G404 -- reproducible offline resampling
	for i := range samples {
		n := 0
		for range days {
			d := days[rng.IntN(len(days))]
			n += d.n
			logLoss[i] += d.total.LogLoss
			brier[i] += d.total.Brier
		}
		logLoss[i] /= float64(n)
		brier[i] /= float64(n)
	}
	slices.Sort(logLoss)
	slices.Sort(brier)
	const lo, hi = samples/40 - 1, samples*39/40 - 1
	return &LossInterval{
		LogLoss: [2]float64{logLoss[lo], logLoss[hi]},
		Brier:   [2]float64{brier[lo], brier[hi]},
	}
}

type opponentSample struct {
	sum   float64
	count int
}

func (s *opponentSample) add(rank int) {
	if rank > 0 {
		s.sum += math.Log(float64(rank))
		s.count++
	}
}

func (e PrematchEvidence) opponentSignal(history []Match, m Match, source enrichment.Source, cutoff time.Time) float64 {
	since := cutoff.AddDate(0, 0, -90)
	var first, second opponentSample
	for _, prior := range history {
		if !prior.AvailableAt.Before(cutoff) || prior.StartedAt.Before(since) || !prior.AvailableAt.After(prior.StartedAt) {
			continue
		}
		if prior.First != m.First && prior.Second != m.First && prior.First != m.Second && prior.Second != m.Second {
			continue
		}
		if !validResult(prior) {
			continue
		}
		at := prematchTime(prior)
		for _, pair := range [][2]common.TeamID{{prior.First, prior.Second}, {prior.Second, prior.First}} {
			switch pair[0] {
			case m.First:
				first.add(e.rank(pair[1], source, at))
			case m.Second:
				second.add(e.rank(pair[1], source, at))
			}
		}
	}
	if first.count == 0 || second.count == 0 {
		return 0
	}
	return logistic(second.sum/float64(second.count) - first.sum/float64(first.count))
}

func (e PrematchEvidence) venueSignal(history []Match, m Match, cutoff time.Time, venue string) float64 {
	if venue == "" {
		return 0
	}
	var same []Match
	for _, prior := range history {
		if prior.AvailableAt.Before(cutoff) && e.venue(prior, prematchTime(prior)) == venue {
			same = append(same, prior)
		}
	}
	rating := Train(same, cutoff).model
	if rating.teams[m.First].maps < MinTeamMaps || rating.teams[m.Second].maps < MinTeamMaps {
		return 0
	}
	return rating.mapProbability(m)
}

// AuditFeatures is an offline replay. It never changes quotes or AI inputs.
func AuditFeatures(history []Match, from time.Time, game competition.GameCode, e PrematchEvidence) FeatureAudit {
	return auditFeatures(history, from, game, e, nil)
}

// An empty poll archive must not fall back to the usual T−15 experiment.
func AuditPollFeatures(history []Match, from time.Time, game competition.GameCode, e PrematchEvidence, polls map[common.MatchID]PollTime) FeatureAudit {
	if polls == nil {
		polls = make(map[common.MatchID]PollTime)
	}
	return auditFeatures(history, from, game, e, polls)
}

func auditFeatures(history []Match, from time.Time, game competition.GameCode, e PrematchEvidence, polls map[common.MatchID]PollTime) FeatureAudit {
	out := FeatureAudit{Version: Version, Unrecorded: []string{"confirmed_substitutions", "player_form", "map_veto"}}
	var sources []enrichment.Source
	for _, source := range []enrichment.Source{enrichment.SourceValveVRS, enrichment.SourceHLTV, enrichment.SourceOpenDota} {
		if !enrichment.RanksGame(source, game) {
			continue
		}
		sources = append(sources, source)
		out.Comparisons = append(out.Comparisons, FeatureComparison{Feature: "opponent_rank_" + strings.ToLower(string(source))})
	}
	venue := len(out.Comparisons)
	out.Comparisons = append(out.Comparisons, FeatureComparison{Feature: "tournament_venue"})
	events := make(map[common.EventID]struct{})
	forecast := prematchTime
	if polls != nil {
		out.Polls = &PollCoverage{}
		forecast = func(m Match) time.Time { return polls[m.ID].CreatedAt }
	}
	replayAt(history, from, forecast, func(m Match, rating model, at time.Time) {
		cutoff := TrainingCutoff(at)
		poll := polls[m.ID]
		matchVenue := e.venue(m, at)
		if out.Polls != nil {
			out.Polls.record(poll, m, matchVenue)
			events[poll.EventID] = struct{}{}
		}
		out.Eligible++
		if rating.teams[m.First].maps < MinTeamMaps || rating.teams[m.Second].maps < MinTeamMaps {
			return
		}
		out.Predicted++
		base := rating.mapProbability(m)
		for i, source := range sources {
			out.Comparisons[i].observe(m, base, e.opponentSignal(history, m, source, cutoff), poll.EventID)
		}
		out.Comparisons[venue].observe(m, base, e.venueSignal(history, m, cutoff, matchVenue), poll.EventID)
	})
	if out.Polls != nil {
		out.Polls.Tournaments = len(events)
	}
	for i := range out.Comparisons {
		out.Comparisons[i].summarize()
	}
	return out
}
