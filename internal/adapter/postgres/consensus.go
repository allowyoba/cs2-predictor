package postgres

import (
	"context"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

// Count in the original poll order, then align both the viewer and the
// group with the same team order as the score on screen.
const voteTally = `
 JOIN LATERAL (
  SELECT count(*) FILTER(WHERE other.option_index=po.option_index) same_choice,
   count(*) total,
   count(*) FILTER(WHERE opt.first_score>opt.second_score) left_votes,
   count(*) FILTER(WHERE opt.first_score<opt.second_score) right_votes
  FROM prediction_vote other JOIN poll_option opt ON opt.poll_id=other.poll_id AND opt.option_index=other.option_index
  WHERE p.status='CLOSED' AND other.poll_id=p.id
 ) tally ON true `

const voteTotals = `tally.same_choice,tally.total,
 CASE WHEN p.first_team_id=t2.team_id THEN tally.right_votes ELSE tally.left_votes END,
 CASE WHEN p.first_team_id=t2.team_id THEN tally.left_votes ELSE tally.right_votes END`

func (r *ScoringRepository) ClosedConsensus(ctx context.Context, user common.UserID, id common.ChatID, matches []common.MatchID) (map[common.MatchID]*scoring.PollConsensus, error) {
	out := make(map[common.MatchID]*scoring.PollConsensus)
	if len(matches) == 0 || id.Value >= 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(matches))
	for i, m := range matches {
		ids[i] = m.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT p.match_id,`+voteTotals+`,
 CASE WHEN p.first_team_id=t2.team_id THEN po.second_score ELSE po.first_score END,
 CASE WHEN p.first_team_id=t2.team_id THEN po.first_score ELSE po.second_score END
 FROM match_poll p JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 JOIN match_team t1 ON t1.match_id=p.match_id AND t1.position=1
 JOIN match_team t2 ON t2.match_id=p.match_id AND t2.position=2
 JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1
 JOIN poll_option po ON po.poll_id=p.id AND po.option_index=v.option_index
 `+voteTally+` WHERE p.chat_id=$2 AND p.status='CLOSED' AND p.match_id=ANY($3) AND `+pollTeamsMatch,
		user.Value, id.Value, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m common.MatchID
		var pick competition.MatchScore
		var same, total, first, second int
		if err := rows.Scan(&m.Value, &same, &total, &first, &second, &pick.First, &pick.Second); err != nil {
			return nil, err
		}
		if consensus := scoring.Consensus(total, same, first, second, pick); consensus != nil {
			out[m] = consensus
		}
	}
	return out, rows.Err()
}
