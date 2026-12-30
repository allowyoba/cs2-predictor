package scoring

import (
	"context"
	"slices"
	"strings"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/platform/common"
)

type ComparisonReader interface {
	CompareForecasts(context.Context, common.UserID, StatsPeriod) (ComparisonReport, error)
}

type ComparisonReport struct {
	Total  ComparisonGroup   `json:"total"`
	Groups []ComparisonGroup `json:"groups"`
}

type ComparisonGroup struct {
	Game       string                 `json:"game,omitempty"`
	Format     string                 `json:"format,omitempty"`
	FormatKind competition.SeriesKind `json:"format_kind,omitempty"`
	Peers      []HeadToHead           `json:"peers,omitempty"`
	Eligible   int                    `json:"eligible"`
	Shared     CommonForecasts        `json:"shared"`
	Majority   MajorityComparison     `json:"majority"`
	AI         HeadToHead             `json:"ai"`
	Model      HeadToHead             `json:"model"`
	Quality    *ModelQuality          `json:"quality,omitempty"`
}

type HitCount struct {
	Correct int `json:"correct"`
	Exact   int `json:"exact"`
}

type CommonForecasts struct {
	Count           int      `json:"count"`
	Mine            HitCount `json:"mine"`
	AI              HitCount `json:"ai"`
	Model           HitCount `json:"model"`
	MajorityCorrect int      `json:"majority_correct"`
}

type MajorityComparison struct {
	Count           int `json:"count"`
	MineCorrect     int `json:"mine_correct"`
	MajorityCorrect int `json:"majority_correct"`
}

type HeadToHead struct {
	Name  string   `json:"name,omitempty"`
	Count int      `json:"count"`
	Mine  HitCount `json:"mine"`
	Other HitCount `json:"other"`
}

type ModelQuality struct {
	Count   int              `json:"count"`
	Brier   float64          `json:"outcome_brier"`
	LogLoss float64          `json:"score_log_loss"`
	Bins    []CalibrationBin `json:"bins"`
}

type CalibrationBin struct {
	From  int     `json:"from"`
	Count int     `json:"count"`
	Mean  float64 `json:"mean"`
	Hits  int     `json:"hits"`
}

type ForecastSample struct {
	Game         competition.GameCode
	Format       competition.SeriesFormat
	Mine, Actual competition.MatchScore
	Majority     competition.Outcome
	AI, Model    *competition.MatchScore
	Loss         *oddsmodel.ForecastLoss
}

func (h *HitCount) add(pick, actual competition.MatchScore) {
	if pick.Outcome() == actual.Outcome() {
		h.Correct++
	}
	if pick == actual {
		h.Exact++
	}
}

func (d *HeadToHead) add(s ForecastSample, other *competition.MatchScore) {
	if other == nil {
		return
	}
	d.Count++
	d.Mine.add(s.Mine, s.Actual)
	d.Other.add(*other, s.Actual)
}

func (q *ModelQuality) add(loss oddsmodel.ForecastLoss) {
	q.Count++
	q.Brier += (loss.Brier - q.Brier) / float64(q.Count)
	q.LogLoss += (loss.LogLoss - q.LogLoss) / float64(q.Count)
	if loss.TopProbability <= 0 {
		return
	}
	from := min(80, int(loss.TopProbability*5)*20)
	i, found := slices.BinarySearchFunc(q.Bins, from, func(bin CalibrationBin, key int) int { return bin.From - key })
	if !found {
		q.Bins = slices.Insert(q.Bins, i, CalibrationBin{From: from})
	}
	b := &q.Bins[i]
	b.Count++
	b.Mean += (loss.TopProbability - b.Mean) / float64(b.Count)
	if loss.TopExact {
		b.Hits++
	}
}

func (g *ComparisonGroup) add(s ForecastSample) {
	g.Eligible++
	g.AI.add(s, s.AI)
	g.Model.add(s, s.Model)
	if s.Loss != nil {
		if g.Quality == nil {
			g.Quality = &ModelQuality{Bins: []CalibrationBin{}}
		}
		g.Quality.add(*s.Loss)
	}
	if s.Majority == "" {
		return
	}
	g.Majority.Count++
	if s.Mine.Outcome() == s.Actual.Outcome() {
		g.Majority.MineCorrect++
	}
	if s.Majority == s.Actual.Outcome() {
		g.Majority.MajorityCorrect++
	}
	if s.AI == nil || s.Model == nil {
		return
	}
	g.Shared.Count++
	g.Shared.Mine.add(s.Mine, s.Actual)
	g.Shared.AI.add(*s.AI, s.Actual)
	g.Shared.Model.add(*s.Model, s.Actual)
	if s.Majority == s.Actual.Outcome() {
		g.Shared.MajorityCorrect++
	}
}

func (r *ComparisonReport) Add(sample ForecastSample) {
	r.Total.add(sample)
	r.segment(sample.Game, sample.Format).add(sample)
}

func (r *ComparisonReport) segment(game competition.GameCode, format competition.SeriesFormat) *ComparisonGroup {
	key := string(game) + ":" + format.Label() + ":" + string(format.Kind)
	i, ok := slices.BinarySearchFunc(r.Groups, key, func(g ComparisonGroup, key string) int {
		return strings.Compare(g.Game+":"+g.Format+":"+string(g.FormatKind), key)
	})
	if !ok {
		r.Groups = slices.Insert(r.Groups, i, ComparisonGroup{Game: string(game), Format: format.Label(), FormatKind: format.Kind})
	}
	return &r.Groups[i]
}

func (r *ComparisonReport) AddPeer(game competition.GameCode, format competition.SeriesFormat, peer HeadToHead) {
	g := &r.Total
	if game != "" {
		g = r.segment(game, format)
	}
	g.Peers = append(g.Peers, peer)
}
