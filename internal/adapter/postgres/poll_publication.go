package postgres

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

// Waiting for odds and recovering a missed publication share the same audience.
// Scoped subscriptions also constrain overlapping team follows in the same event.
const withinPollScope = `NOT EXISTS (
 SELECT 1 FROM event_subscription lim
 WHERE lim.chat_id=c.id AND lim.event_id=m.event_id AND lim.active AND lim.poll_match_ids IS NOT NULL
 AND (lim.poll_until<=now() OR NOT COALESCE(m.id=ANY(lim.poll_match_ids),false))
)`

const publicationAudience = `
 WITH fixtures AS NOT MATERIALIZED (
  SELECT m.id,m.event_id,m.scheduled_at,e.game_id,m.series_kind,m.series_size,
         a.team_id AS team_a,b.team_id AS team_b
  FROM esport_match m JOIN tournament_event e ON e.id=m.event_id
  JOIN match_team a ON a.match_id=m.id AND a.position=1
  JOIN match_team b ON b.match_id=m.id AND b.position=2
  WHERE m.status='NOT_STARTED' AND e.status IN ('UPCOMING','RUNNING')
    AND m.scheduled_at>$1 AND m.scheduled_at<=$1::timestamptz+interval '24 hours'
    AND (m.actual_started_at IS NULL OR m.actual_started_at >= m.scheduled_at)
 ), audience AS (
  SELECT m.id,s.chat_id FROM fixtures m JOIN event_subscription s ON s.event_id=m.event_id WHERE s.active
  UNION
  SELECT m.id,ts.chat_id FROM fixtures m JOIN target_follow_match fm ON fm.match_id=m.id
  JOIN target_subscription ts ON ts.id=fm.subscription_id WHERE ` + currentRecordedFollow + `
 )
`

const duePollPublications = publicationAudience + `
 SELECT m.id AS match_id,a.chat_id,COALESCE(et.topic_id,c.default_topic_id) AS topic_id,
        m.scheduled_at,m.event_id,m.team_a,m.team_b,m.series_kind,m.series_size
 FROM fixtures m JOIN audience a ON a.id=m.id
 JOIN telegram_chat c ON c.id=a.chat_id AND c.active
 JOIN chat_enabled_game g ON g.chat_id=a.chat_id AND g.game_id=m.game_id
 LEFT JOIN chat_odds_setting os ON os.chat_id=a.chat_id
 LEFT JOIN event_odds_mode eom ON eom.chat_id=a.chat_id AND eom.event_id=m.event_id
 LEFT JOIN event_topic et ON et.chat_id=a.chat_id AND et.event_id=m.event_id
 LEFT JOIN match_poll p ON p.match_id=m.id AND p.chat_id=a.chat_id
 WHERE ` + withinPollScope + ` AND (m.scheduled_at<=$2 OR (COALESCE(eom.enabled,os.enabled) AND os.publication_mode='WAIT'))
   AND (p.id IS NULL OR (p.status='OPEN' AND p.telegram_poll_id IS NULL AND p.telegram_message_id IS NULL
   AND NOT EXISTS (SELECT FROM match_poll_attempt a WHERE a.poll_id=p.id)))`

func (r *CompetitionRepository) DuePollPublications(ctx context.Context, now, urgentBy time.Time) ([]prediction.PollPublication, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
  SELECT match_id,chat_id,topic_id FROM (`+duePollPublications+`) due
  ORDER BY scheduled_at,match_id,chat_id LIMIT 100`, now, urgentBy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []prediction.PollPublication
	for rows.Next() {
		var p prediction.PollPublication
		if err := rows.Scan(&p.MatchID.Value, &p.ChatID.Value, &p.TopicID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *CompetitionRepository) PublicationCurrent(ctx context.Context, now, urgentBy time.Time, m competition.Match, dst prediction.PollPublication) (bool, error) {
	if dst.MatchID != m.ID || !m.ParticipantsKnown() || m.ScheduledAt == nil {
		return false, nil
	}
	var valid bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
  SELECT EXISTS (SELECT 1 FROM (`+duePollPublications+`) due
   WHERE match_id=$3 AND chat_id=$4 AND topic_id IS NOT DISTINCT FROM $5::bigint
   AND scheduled_at=$6 AND event_id=$7 AND team_a=$8 AND team_b=$9 AND series_kind=$10 AND series_size=$11)`,
		now, urgentBy, m.ID.Value, dst.ChatID.Value, dst.TopicID, m.ScheduledAt, m.EventID.Value,
		m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, m.Format.Kind, m.Format.Size).Scan(&valid)
	return valid, err
}

// A failed send is still a draft. Freeze the mode on the successful attempt.
func (r *PredictionRepository) RefreshPollDraft(ctx context.Context, id common.PollID, closes time.Time, topic *int64) (competition.PointsMode, error) {
	var mode competition.PointsMode
	err := executor(ctx, r.pool).QueryRow(ctx, `UPDATE match_poll p SET points_mode=`+effectivePointsMode+`,
  topic_id=$3,closes_at=$2,updated_at=now() FROM telegram_chat c,esport_match m
  WHERE p.id=$1 AND c.id=p.chat_id AND c.active AND m.id=p.match_id AND m.scheduled_at=$2
  AND p.status='OPEN' AND p.telegram_poll_id IS NULL AND p.telegram_message_id IS NULL
  AND NOT EXISTS (SELECT FROM match_poll_attempt a WHERE a.poll_id=p.id)
  RETURNING p.points_mode`, id.Value, closes, topic).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		var held bool
		if checkErr := executor(ctx, r.pool).QueryRow(ctx, "SELECT EXISTS(SELECT FROM match_poll_attempt WHERE poll_id=$1)", id.Value).Scan(&held); checkErr != nil {
			return mode, checkErr
		}
		if held {
			return mode, prediction.ErrPollUnconfirmed
		}
	}
	return mode, err
}

// AutomaticPublicationCurrent is only called for undelivered polls found during fan-out.
func (r *CompetitionRepository) AutomaticPublicationCurrent(ctx context.Context, m competition.Match, chatID common.ChatID, topic *int64) (bool, error) {
	var current bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
 SELECT EXISTS (
 SELECT 1 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id
 JOIN telegram_chat c ON c.id=$2 AND c.active
 JOIN chat_enabled_game g ON g.chat_id=c.id AND g.game_id=e.game_id
 LEFT JOIN event_topic et ON et.chat_id=c.id AND et.event_id=e.id
 WHERE `+withinPollScope+` AND m.id=$1 AND m.event_id=$3 AND m.scheduled_at=$4 AND m.status='NOT_STARTED'
 AND e.status IN ('UPCOMING','RUNNING')
 AND COALESCE(et.topic_id,c.default_topic_id) IS NOT DISTINCT FROM $5::bigint
 AND (EXISTS (SELECT 1 FROM event_subscription s WHERE s.event_id=e.id AND s.chat_id=c.id AND s.active)
 OR EXISTS (SELECT 1 FROM target_follow_match fm JOIN target_subscription ts ON ts.id=fm.subscription_id
 WHERE fm.match_id=m.id AND ts.chat_id=c.id AND `+currentRecordedFollow+`)))`, m.ID.Value, chatID.Value, m.EventID.Value, m.ScheduledAt, topic).Scan(&current)
	return current, err
}

// Called under the same match/chat lock as direct publication and repair.
func (o *Outbox) RequestMatchPoll(ctx context.Context, m competition.Match, chat common.ChatID, topic *int64) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at)
 SELECT gen_random_uuid(),'match',$1::uuid::text,'telegram.match-poll',
 jsonb_build_object('version',1,'chatId',$2::bigint,'topicId',CASE WHEN NOT EXISTS (
 SELECT 1 FROM telegram_chat c LEFT JOIN event_topic et ON et.chat_id=c.id AND et.event_id=$4
 WHERE c.id=$2 AND COALESCE(et.topic_id,c.default_topic_id) IS NOT NULL) THEN $3::bigint END),now()
 WHERE NOT EXISTS (SELECT 1 FROM outbox_event WHERE aggregate_id=$1::uuid::text AND payload->>'chatId'=$2::bigint::text
 AND event_type='telegram.match-poll' AND published_at IS NULL AND discarded_at IS NULL)
 AND NOT EXISTS (SELECT 1 FROM match_poll p WHERE p.match_id=$1 AND p.chat_id=$2 AND
 (p.status<>'OPEN' OR p.telegram_poll_id IS NOT NULL OR p.telegram_message_id IS NOT NULL
 OR EXISTS(SELECT 1 FROM match_poll_attempt a WHERE a.poll_id=p.id)))`, m.ID.Value, chat.Value, topic, m.EventID.Value)
	return err
}
