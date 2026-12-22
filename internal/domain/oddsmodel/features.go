package oddsmodel

import (
	"math"
	"strings"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/platform/common"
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

func (e PrematchEvidence) venue(m Match) string {
	at := m.StartedAt.Add(-PrematchHorizon)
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

type FeatureAudit struct {
	Version     string              `json:"version"`
	Eligible    int                 `json:"eligible"`
	Predicted   int                 `json:"predicted"`
	Unrecorded  []string            `json:"unrecorded"`
	Comparisons []FeatureComparison `json:"comparisons"`
}

type FeatureComparison struct {
	Feature   string       `json:"feature"`
	Count     int          `json:"count"`
	Days      int          `json:"match_days"`
	Baseline  *FeatureLoss `json:"baseline"`
	Candidate *FeatureLoss `json:"candidate"`
	lastDay   string
}

type FeatureLoss struct {
	LogLoss float64 `json:"exact_score_log_loss"`
	Brier   float64 `json:"outcome_brier"`
}

func (s *FeatureLoss) add(m Match, p float64, n int) {
	logLoss, brierLoss := forecastLoss(scoreDistribution(m.Format, p), m.Final)
	s.LogLoss += (logLoss - s.LogLoss) / float64(n)
	s.Brier += (brierLoss - s.Brier) / float64(n)
}

func (s *FeatureComparison) observe(m Match, base, signal float64) {
	if signal <= 0 || signal >= 1 {
		return
	}
	if s.Count == 0 {
		s.Baseline = &FeatureLoss{}
		s.Candidate = &FeatureLoss{}
	}
	day := m.StartedAt.UTC().Format(time.DateOnly)
	if s.lastDay != day {
		s.lastDay = day
		s.Days++
	}
	s.Count++
	s.Baseline.add(m, base, s.Count)
	// Fixed before looking at holdout results. Each signal is tested independently.
	s.Candidate.add(m, 0.8*base+0.2*signal, s.Count)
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

func (e PrematchEvidence) opponentSignal(history []Match, m Match, source enrichment.Source) float64 {
	cutoff := TrainingCutoff(m.StartedAt.Add(-PrematchHorizon))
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
		at := prior.StartedAt.Add(-PrematchHorizon)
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

func (e PrematchEvidence) venueSignal(history []Match, m Match) float64 {
	venue := e.venue(m)
	if venue == "" {
		return 0
	}
	cutoff := TrainingCutoff(m.StartedAt.Add(-PrematchHorizon))
	var same []Match
	for _, prior := range history {
		if prior.AvailableAt.Before(cutoff) && e.venue(prior) == venue {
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
	replayPrematch(history, from, func(m Match, rating model) {
		out.Eligible++
		if rating.teams[m.First].maps < MinTeamMaps || rating.teams[m.Second].maps < MinTeamMaps {
			return
		}
		out.Predicted++
		base := rating.mapProbability(m)
		for i, source := range sources {
			out.Comparisons[i].observe(m, base, e.opponentSignal(history, m, source))
		}
		out.Comparisons[venue].observe(m, base, e.venueSignal(history, m))
	})
	return out
}
