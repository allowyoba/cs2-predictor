package postgres

import (
	"context"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// UserTeamBias compares picks and wins over the same matches. Include both teams, even
// when the user backed the opponent.
//
// Use the poll's captured team order for the picked side; the provider can reorder
// match opponents later.
func (r *ScoringRepository) UserTeamBias(ctx context.Context, userID common.UserID, limit int) ([]scoring.TeamBias, error) {
	return r.ScopedUserTeamBias(ctx, userID, "", nil, limit)
}

func (r *ScoringRepository) ScopedUserTeamBias(ctx context.Context, userID common.UserID, game competition.GameCode, chatID *common.ChatID, limit int) ([]scoring.TeamBias, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, personalPredictionPicks+`,
sides AS (
    SELECT game,picked,winner,correct,first_id AS team FROM picks
    UNION ALL
    SELECT game,picked,winner,correct,second_id FROM picks
)
SELECT s.team, COALESCE(t.name, ''), s.game,
       COUNT(*) AS matches,
       COUNT(*) FILTER (WHERE s.picked = s.team) AS picks,
       COUNT(*) FILTER (WHERE s.winner = s.team) AS wins,
       COUNT(*) FILTER (WHERE s.correct) AS correct
  FROM sides s
  LEFT JOIN team t ON t.id = s.team
 GROUP BY s.team, t.name, s.game
 ORDER BY COUNT(*) DESC, t.name
 LIMIT $4`, userID.Value, string(game), chatValue(chatID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.TeamBias
	for rows.Next() {
		var bias scoring.TeamBias
		if err := rows.Scan(&bias.TeamID.Value, &bias.TeamName, &bias.Game,
			&bias.Matches, &bias.Picks, &bias.Wins, &bias.Correct); err != nil {
			return nil, err
		}
		out = append(out, bias)
	}
	return out, rows.Err()
}

var _ scoring.BiasRepository = (*ScoringRepository)(nil)
