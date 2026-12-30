package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"time"
)

var _ scoring.TeamFormReader = (*ScoringRepository)(nil)

func (r *ScoringRepository) TeamForm(ctx context.Context, id common.ChatID, user common.UserID, team common.TeamID, now time.Time) (scoring.TeamForm, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
 WITH settled AS (`+settledGroupPolls+`
 AND (mt1.team_id=$3 OR mt2.team_id=$3))
 SELECT v.user_id,COALESCE(NULLIF(u.nickname,''),u.display_name),
 count(*),count(*) FILTER(WHERE sign(po.first_score-po.second_score)=sign(s.first_score-s.second_score)),
 count(*) FILTER(WHERE a.kind='EXACT_SCORE'),COALESCE(sum(a.points),0),c.exact_tiebreak
 FROM settled s
 JOIN prediction_vote v ON v.poll_id=s.id
 JOIN telegram_user u ON u.id=v.user_id
 JOIN poll_option po ON po.poll_id=s.id AND po.option_index=v.option_index
 JOIN telegram_chat c ON c.id=s.chat_id
 LEFT JOIN score_award a ON a.poll_id=s.id AND a.user_id=v.user_id
 GROUP BY v.user_id,u.id,c.exact_tiebreak`, id.Value, now, team.Value)
	if err != nil {
		return scoring.TeamForm{}, err
	}
	defer rows.Close()
	var standings []scoring.UserStanding
	for rows.Next() {
		var row scoring.UserStanding
		if err := rows.Scan(&row.UserID.Value, &row.DisplayName, &row.Predictions, &row.CorrectPredictions, &row.ExactPredictions, &row.Points, &row.ExactTiebreak); err != nil {
			return scoring.TeamForm{}, err
		}
		standings = append(standings, row)
	}
	if err := rows.Err(); err != nil {
		return scoring.TeamForm{}, err
	}
	ranked := scoring.DenseRank(standings)
	report := scoring.TeamForm{Leaders: ranked[:min(len(ranked), 5)]}
	for _, row := range ranked {
		if row.UserID == user {
			report.Mine = row
			break
		}
	}
	return report, nil
}
