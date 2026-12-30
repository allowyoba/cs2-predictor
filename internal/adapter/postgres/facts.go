package postgres

import (
	"context"

	"cybersport-predictor/internal/domain/competition"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// UserPredictionFacts loads settled votes with tier, stage, format, teams and ranks for
// the personal insight screens.
//
// Take both ranks from the same feed; HLTV and Valve positions aren't interchangeable.
// If neither feed ranks both teams, leave both ranks null.
func (r *ScoringRepository) UserPredictionFacts(ctx context.Context, userID common.UserID, limit int) ([]scoring.PredictionFact, error) {
	return r.ScopedUserPredictionFacts(ctx, userID, "", nil, limit)
}

func (r *ScoringRepository) ScopedUserPredictionFacts(ctx context.Context, userID common.UserID, game competition.GameCode, chatID *common.ChatID, limit int) ([]scoring.PredictionFact, error) {
	var chatFilter *int64
	if chatID != nil {
		chatFilter = &chatID.Value
	}
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, personalPredictionPicks+`,
ranked AS (
    SELECT team_id, source, global_rank
      FROM team_ranking
     WHERE global_rank IS NOT NULL
), recent AS (
    SELECT *,CASE picked WHEN first_id THEN second_id WHEN second_id THEN first_id END AS other_id
      FROM picks
     ORDER BY played_at DESC,poll_id DESC
     LIMIT $4
)
SELECT k.played_at, k.game, k.chat_id, k.tier, k.stage, k.series_kind, k.series_size,
       COALESCE(pt.name, ''), COALESCE(ot.name, ''),
       pair.picked_rank, pair.other_rank,
       k.correct, k.picked IS NULL AS predicted_draw
  FROM recent k
  LEFT JOIN team pt ON pt.id = k.picked
  LEFT JOIN team ot ON ot.id = k.other_id
  -- One feed, both sides. HLTV first where it has an opinion: it is the
  -- Counter-Strike authority and its scale is the tighter of the two.
  LEFT JOIN LATERAL (
      SELECT p.global_rank AS picked_rank, o.global_rank AS other_rank
        FROM ranked p
        JOIN ranked o ON o.source = p.source AND o.team_id = k.other_id
       WHERE p.team_id = k.picked
       ORDER BY CASE p.source WHEN 'HLTV' THEN 0 ELSE 1 END
       LIMIT 1
  ) pair ON true
 ORDER BY k.played_at DESC, k.poll_id DESC`, userID.Value, string(game), chatFilter, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.PredictionFact
	for rows.Next() {
		var fact scoring.PredictionFact
		if err := rows.Scan(&fact.PlayedAt, &fact.Game, &fact.ChatID.Value, &fact.EventTier, &fact.Stage,
			&fact.Format.Kind, &fact.Format.Size,
			&fact.PickedTeam, &fact.OpponentTeam,
			&fact.PickedRank, &fact.OpponentRank, &fact.Correct, &fact.PredictedDraw); err != nil {
			return nil, err
		}
		out = append(out, fact)
	}
	return out, rows.Err()
}

var _ scoring.FactsRepository = (*ScoringRepository)(nil)
