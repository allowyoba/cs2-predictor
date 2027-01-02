package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

const mapAudience = `(EXISTS(SELECT FROM event_subscription es JOIN telegram_chat c ON c.id=es.chat_id
 JOIN chat_enabled_game eg ON eg.chat_id=c.id AND eg.game_id=e.game_id
 WHERE es.event_id=m.event_id AND es.active AND c.active)
 OR EXISTS(SELECT FROM target_follow_match fm JOIN target_subscription ts ON ts.id=fm.subscription_id
 JOIN telegram_chat c ON c.id=ts.chat_id WHERE c.active AND fm.match_id=m.id AND ` + currentRecordedFollow + `))`

// ClaimMapRefresh runs under the Data job lock. Keep retry times across restarts.
func (r *CompetitionRepository) ClaimMapRefresh(ctx context.Context, window time.Duration) (*competition.Match, uuid.UUID, error) {
	var match *competition.Match
	token := uuid.New()
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		var id common.MatchID
		err := executor(ctx, r.pool).QueryRow(ctx, `
 WITH candidate AS (
 SELECT m.id,m.version FROM esport_match m JOIN tournament_event e ON e.id=m.event_id
 JOIN game g ON g.id=e.game_id AND g.code='CS2'
 JOIN data_provider p ON p.id=m.provider_id AND p.code='PANDASCORE'
 LEFT JOIN cs2_map_refresh r ON r.match_id=m.id
 WHERE m.status='FINISHED' AND m.first_score IS NOT NULL AND m.external_id ~ '^[1-9][0-9]*$'
 AND m.result_observed_at BETWEEN now()-$1::interval AND now()
 AND (r.match_id IS NULL OR r.match_version<>m.version OR r.next_at<=now())
 AND NOT EXISTS(SELECT FROM cs2_map_refresh WHERE claimed_at>now()-interval '1 minute')
 AND `+mapAudience+`
 ORDER BY r.claimed_at NULLS FIRST,m.result_observed_at DESC,m.id
 LIMIT 1 FOR UPDATE OF m SKIP LOCKED
 )
 INSERT INTO cs2_map_refresh(match_id,match_version,token,claimed_at,next_at)
 SELECT id,version,$2,now(),now()+interval '1 hour' FROM candidate
 ON CONFLICT(match_id) DO UPDATE SET match_version=excluded.match_version,token=excluded.token,
 claimed_at=excluded.claimed_at,next_at=excluded.next_at
 WHERE cs2_map_refresh.match_version<>excluded.match_version OR cs2_map_refresh.next_at<=now()
 RETURNING match_id`, window, token).Scan(&id.Value)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		match, err = r.FindMatch(ctx, id)
		return err
	})
	return match, token, err
}

func (r *CompetitionRepository) FinishMapRefresh(ctx context.Context, id common.MatchID, token uuid.UUID, maps []competition.MapScore) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		db := executor(ctx, r.pool)
		var score competition.MatchScore
		var format competition.SeriesFormat
		err := db.QueryRow(ctx, `SELECT m.first_score,m.second_score,m.series_kind,m.series_size FROM esport_match m
 JOIN cs2_map_refresh r ON r.match_id=m.id AND r.match_version=m.version
 WHERE m.id=$1 AND r.token=$2 AND r.claimed_at>now()-interval '2 minutes'
 AND m.status='FINISHED' FOR UPDATE OF m,r`, id.Value, token).Scan(&score.First, &score.Second, &format.Kind, &format.Size)
		if err != nil {
			return err
		}
		delay := 15 * time.Minute
		if format.CompleteMaps(maps, &score) {
			batch := &pgx.Batch{}
			if err := queueMapScores(batch, competition.Match{ID: id, Maps: maps}); err != nil {
				return err
			}
			if err := db.SendBatch(ctx, batch).Close(); err != nil {
				return err
			}
			delay = 24 * time.Hour
		}
		tag, err := db.Exec(ctx, `UPDATE cs2_map_refresh SET token=NULL,next_at=clock_timestamp()+$2::interval
 WHERE match_id=$1 AND token=$3 AND claimed_at>clock_timestamp()-interval '2 minutes'`, id.Value, delay, token)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("expired map refresh claim")
		}
		return err
	})
}
