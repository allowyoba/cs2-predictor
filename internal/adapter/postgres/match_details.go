package postgres

import (
	"context"
	"encoding/json"

	"cybersport-predictor/internal/domain/competition"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (r *CompetitionRepository) saveMatchDetails(ctx context.Context, m competition.Match) (bool, error) {
	batch := &pgx.Batch{}
	if err := queueMapScores(batch, m); err != nil {
		return false, err
	}
	if err := queueMatchStreams(batch, m); err != nil {
		return false, err
	}
	if m.TournamentVenue != "" && m.Status == competition.MatchNotStarted && m.ScheduledAt != nil && m.ActualStartedAt == nil {
		batch.Queue(`INSERT INTO prematch_venue(match_id,stage_id,venue)
 SELECT id,stage_id,$2 FROM esport_match WHERE id=$1 AND stage_id IS NOT NULL AND scheduled_at>clock_timestamp()
 AND $2::text IN ('online','offline','online/offline') ON CONFLICT DO NOTHING`, m.ID.Value, m.TournamentVenue)
	}
	var teamsChanged bool
	queueMatchTeams(batch, m, func(tag pgconn.CommandTag) error {
		teamsChanged = teamsChanged || tag.RowsAffected() > 0
		return nil
	})
	err := executor(ctx, r.pool).SendBatch(ctx, batch).Close()
	return teamsChanged, err
}

func queueMapScores(batch *pgx.Batch, m competition.Match) error {
	if len(m.Maps) == 0 {
		return nil
	}
	raw, err := json.Marshal(m.Maps)
	if err != nil {
		return err
	}
	batch.Queue(`DELETE FROM match_map_score s WHERE match_id=$1
 AND NOT EXISTS(SELECT 1 FROM jsonb_to_recordset($2::jsonb) AS n(position integer) WHERE n.position=s.position)`, m.ID.Value, raw)
	batch.Queue(`INSERT INTO match_map_score(match_id,position,name,first_score,second_score,observed_at)
 SELECT $1,position,name,"first","second",now() FROM jsonb_to_recordset($2::jsonb) AS n(position integer,name text,"first" integer,"second" integer)
 ON CONFLICT(match_id,position) DO UPDATE SET name=excluded.name,first_score=excluded.first_score,second_score=excluded.second_score,observed_at=excluded.observed_at
 WHERE (match_map_score.name,match_map_score.first_score,match_map_score.second_score) IS DISTINCT FROM (excluded.name,excluded.first_score,excluded.second_score)`, m.ID.Value, raw)
	return nil
}

func queueMatchStreams(batch *pgx.Batch, m competition.Match) error {
	// A provider may repeat a URL; the last occurrence is its final value.
	byURL := map[string]competition.Stream{}
	for _, stream := range m.Streams {
		if stream.URL != "" {
			byURL[stream.URL] = stream
		}
	}
	streams := make([]competition.Stream, 0, len(byURL))
	for _, stream := range byURL {
		streams = append(streams, stream)
	}
	raw, err := json.Marshal(streams)
	if err != nil {
		return err
	}
	batch.Queue(`DELETE FROM match_stream s WHERE match_id=$1
 AND NOT EXISTS(SELECT 1 FROM jsonb_to_recordset($2::jsonb) AS n(url text) WHERE n.url=s.url)`, m.ID.Value, raw)
	batch.Queue(`INSERT INTO match_stream(match_id,url,language,main,official)
 SELECT $1,url,language,main,official FROM jsonb_to_recordset($2::jsonb) AS n(url text,language text,main boolean,official boolean)
 ON CONFLICT(match_id,url) DO UPDATE SET language=excluded.language,main=excluded.main,official=excluded.official
 WHERE (match_stream.language,match_stream.main,match_stream.official) IS DISTINCT FROM (excluded.language,excluded.main,excluded.official)`, m.ID.Value, raw)
	return nil
}

func queueMatchTeams(batch *pgx.Batch, m competition.Match, recordChange func(pgconn.CommandTag) error) {
	ids := []uuid.UUID{}
	positions := []int32{}
	for i, team := range []*competition.Team{m.FirstTeam, m.SecondTeam} {
		if team != nil {
			ids = append(ids, team.ID.Value)
			positions = append(positions, int32(i+1))
		}
	}
	// Delete changed pairs first so a reversed team order cannot violate the team key.
	batch.Queue(`DELETE FROM match_team t WHERE match_id=$1 AND NOT EXISTS(
 SELECT 1 FROM unnest($2::integer[],$3::uuid[]) AS n(position,team_id) WHERE n.position=t.position AND n.team_id=t.team_id)`, m.ID.Value, positions, ids).Exec(recordChange)
	batch.Queue(`INSERT INTO match_team(match_id,position,team_id)
 SELECT $1,position,team_id FROM unnest($2::integer[],$3::uuid[]) AS n(position,team_id) ON CONFLICT(match_id,position) DO NOTHING`, m.ID.Value, positions, ids).Exec(recordChange)
}

// SaveMatch holds the fixture row lock. Null scores withdraw a previously observed result.
func (r *CompetitionRepository) recordResult(ctx context.Context, m competition.Match, teamsChanged bool) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `WITH previous AS (
 SELECT * FROM match_result_observation WHERE match_id=$1 ORDER BY revision DESC LIMIT 1
 ), current_result AS (
 SELECT m.id,e.game_id,m.provider_id,m.event_id,a.team_id AS first_team_id,b.team_id AS second_team_id,
 m.series_kind,m.series_size,
 CASE WHEN m.status='FINISHED' AND m.result_observed_at IS NOT NULL THEN m.first_score END AS first_score,
 CASE WHEN m.status='FINISHED' AND m.result_observed_at IS NOT NULL THEN m.second_score END AS second_score
 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id
 LEFT JOIN match_team a ON a.match_id=m.id AND a.position=1
 LEFT JOIN match_team b ON b.match_id=m.id AND b.position=2 WHERE m.id=$1
 ), revision AS (
 INSERT INTO match_result_observation(match_id,revision,game_id,provider_id,event_id,first_team_id,second_team_id,series_kind,series_size,first_score,second_score)
 SELECT c.id,COALESCE(p.revision,0)+1,c.game_id,c.provider_id,c.event_id,c.first_team_id,c.second_team_id,c.series_kind,c.series_size,c.first_score,c.second_score
 FROM current_result c LEFT JOIN previous p ON true
 WHERE (c.first_score IS NOT NULL OR p.first_score IS NOT NULL)
 AND (c.game_id,c.provider_id,c.event_id,c.first_team_id,c.second_team_id,c.series_kind,c.series_size,c.first_score,c.second_score)
 IS DISTINCT FROM (p.game_id,p.provider_id,p.event_id,p.first_team_id,p.second_team_id,p.series_kind,p.series_size,p.first_score,p.second_score)
 RETURNING match_id
 ), withdrawn AS (
 DELETE FROM match_map_score WHERE match_id=$1 AND $2 AND ($3 OR EXISTS(SELECT 1 FROM revision))
 RETURNING match_id,position,name,first_score,second_score,observed_at
 )
 INSERT INTO withdrawn_map_score(match_id,position,name,first_score,second_score,observed_at)
 SELECT * FROM withdrawn`, m.ID.Value, len(m.Maps) == 0, teamsChanged)
	return err
}
