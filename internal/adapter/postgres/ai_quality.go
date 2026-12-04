package postgres

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"sort"
)

func (r *ScoringRepository) AIQuality(ctx context.Context, user common.UserID, period scoring.StatsPeriod) (*common.AIQuality, error) {
	clause, extra := userPeriodClause(period)
	args := append([]any{user.Value}, extra...)
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT m.id,g.code,m.series_kind,m.series_size,
 f.first_score,f.second_score,m.first_score,m.second_score,t1.team_id=f.first_team_id,f.confidence,
 CAST(EXTRACT(EPOCH FROM (COALESCE(m.actual_started_at,m.scheduled_at) - f.predicted_at)) AS bigint)`+aiForecastMatchFrom+`
 JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1
 JOIN telegram_chat c ON c.id=p.chat_id
 JOIN tournament_event e ON e.id=m.event_id JOIN game g ON g.id=e.game_id
 WHERE `+aiSettledForecastEligible+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &common.AIQuality{Groups: []common.AIQualityGroup{}, Confidence: []common.AIConfidenceBin{}}
	groups := map[string]*common.AIQualityGroup{}
	bins := map[int]*common.AIConfidenceBin{}
	horizons := []common.AIQualityHorizon{{Window: "under_15m"}, {Window: "15m_1h"}, {Window: "1h_plus"}}
	for rows.Next() {
		var id, game string
		var format competition.SeriesFormat
		var predicted, actual competition.MatchScore
		var aligned bool
		var confidence *int
		var seconds int64
		if err := rows.Scan(&id, &game, &format.Kind, &format.Size, &predicted.First, &predicted.Second, &actual.First, &actual.Second, &aligned, &confidence, &seconds); err != nil {
			return nil, err
		}
		if !aligned {
			predicted.First, predicted.Second = predicted.Second, predicted.First
		}
		points, kind, correct := scoring.Calculate(predicted, actual, format)
		key := game + ":" + format.Label()
		group := groups[key]
		if group == nil {
			group = &common.AIQualityGroup{Game: game, Format: format.Label()}
			groups[key] = group
		}
		group.Predictions++
		group.Points += points
		if correct {
			group.Correct++
		}
		if kind == scoring.AwardExactScore {
			group.Exact++
		}
		addAIHorizon(horizons, seconds, kind == scoring.AwardExactScore)
		addAIConfidence(group, bins, confidence, kind == scoring.AwardExactScore)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		out.Groups = append(out.Groups, *groups[key])
	}
	for from := 0; from <= 80; from += 20 {
		if bin := bins[from]; bin != nil {
			out.Confidence = append(out.Confidence, *bin)
		}
	}
	for _, horizon := range horizons {
		if horizon.Count > 0 {
			out.Horizons = append(out.Horizons, horizon)
		}
	}
	return out, nil
}

func addAIHorizon(horizons []common.AIQualityHorizon, seconds int64, exact bool) {
	idx := 0
	switch {
	case seconds >= 3600:
		idx = 2
	case seconds >= 900:
		idx = 1
	}
	horizons[idx].Count++
	if exact {
		horizons[idx].Exact++
	}
}

func addAIConfidence(group *common.AIQualityGroup, bins map[int]*common.AIConfidenceBin, confidence *int, exact bool) {
	if confidence != nil {
		group.ConfidenceCount++
		group.ConfidenceSum += *confidence
		from := min(*confidence/20*20, 80)
		bin := bins[from]
		if bin == nil {
			bin = &common.AIConfidenceBin{From: from, To: min(from+19, 100)}
			if from == 80 {
				bin.To = 100
			}
			bins[from] = bin
		}
		bin.Count++
		if exact {
			bin.Exact++
		}
	}
}
