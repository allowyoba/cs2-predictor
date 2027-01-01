package postgres

import (
	"context"

	"cybersport-predictor/internal/domain/competition"
)

// RecordGames runs after settlement. Lock separately so concurrent refreshes see the latest revision.
func (r *CompetitionRepository) RecordGames(ctx context.Context, m competition.Match, games []competition.GameResult) error {
	if !m.ConfirmGames(games) {
		return nil
	}
	ids := make([]string, len(games))
	first := make([]bool, len(games))
	lengths := make([]int64, len(games))
	for i, g := range games {
		ids[i], first[i], lengths[i] = g.ExternalID, g.WinnerExternalID == m.FirstTeam.ExternalID, int64(max(0, g.DurationSeconds))
	}
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		tag, err := ex.Exec(ctx, `SELECT id FROM esport_match WHERE id=$1 AND status='FINISHED' AND event_id=$2 AND external_id=$3 FOR UPDATE`, m.ID.Value, m.EventID.Value, m.ExternalID)
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
		_, err = ex.Exec(ctx, `WITH latest AS (
 SELECT * FROM match_result_observation WHERE match_id=$1 ORDER BY revision DESC LIMIT 1
 ), incoming AS (
 SELECT o.match_id,o.revision AS result_revision,n.pos::integer AS position,n.external_id,
 CASE WHEN n.first_won THEN o.first_team_id ELSE o.second_team_id END AS winner,
 COALESCE(NULLIF(n.seconds,0),(
 SELECT d.duration_seconds FROM match_game_observation d
 JOIN match_result_observation prev ON prev.match_id=d.match_id AND prev.revision=d.result_revision
 WHERE d.match_id=o.match_id AND d.external_id=n.external_id AND d.duration_seconds IS NOT NULL
 AND (prev.event_id,prev.game_id,prev.provider_id)=(o.event_id,o.game_id,o.provider_id)
 AND ((prev.first_team_id,prev.second_team_id)=(o.first_team_id,o.second_team_id)
   OR (prev.second_team_id,prev.first_team_id)=(o.first_team_id,o.second_team_id))
 ORDER BY d.result_revision DESC,d.observed_at DESC,d.revision DESC LIMIT 1
 )) AS duration
 FROM latest o JOIN game g ON g.id=o.game_id AND g.code='DOTA2'
 CROSS JOIN unnest($8::text[],$9::boolean[],$10::bigint[]) WITH ORDINALITY AS n(external_id,first_won,seconds,pos)
 WHERE (o.first_team_id,o.second_team_id,o.first_score,o.second_score,o.series_kind,o.series_size)=($2,$3,$4,$5,$6,$7)
 )
 INSERT INTO match_game_observation(match_id,result_revision,position,revision,external_id,winner_team_id,duration_seconds,observed_at)
 SELECT i.match_id,i.result_revision,i.position,COALESCE(p.revision,0)+1,i.external_id,i.winner,
 i.duration,statement_timestamp()
 FROM incoming i LEFT JOIN LATERAL (
 SELECT * FROM match_game_observation WHERE match_id=i.match_id AND result_revision=i.result_revision AND position=i.position
 ORDER BY revision DESC LIMIT 1
 ) p ON true
 WHERE (i.external_id,i.winner) IS DISTINCT FROM (p.external_id,p.winner_team_id)
 OR (i.duration IS NOT NULL AND i.duration IS DISTINCT FROM p.duration_seconds)`, m.ID.Value, m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, m.Score.First, m.Score.Second, m.Format.Kind, m.Format.Size, ids, first, lengths)
		return err
	})
}
