package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

var _ scoring.PlayoffReader = (*ScoringRepository)(nil)

// A group subscription makes the bracket visible before the first pick.
// Personal history can outlive that subscription, group poll links cannot.
const playoffEvents = `
WITH history AS (
 SELECT DISTINCT m.event_id FROM prediction_vote v
 JOIN match_poll p ON p.id=v.poll_id AND p.status<>'CANCELLED'
 JOIN esport_match m ON m.id=p.match_id
 WHERE v.user_id=$1 AND ($3::bigint IS NULL OR p.chat_id=$3)
), personal AS (
 SELECT event_id FROM playoff_pick WHERE user_id=$1 AND ($3::bigint IS NULL OR $3=$1)
), followed AS (
 SELECT s.event_id FROM event_subscription s
 JOIN telegram_chat c ON c.id=s.chat_id AND c.active
 JOIN tournament_event e ON e.id=s.event_id
 JOIN chat_enabled_game ceg ON ceg.chat_id=c.id AND ceg.game_id=e.game_id
 WHERE s.chat_id=$3 AND s.active AND e.status IN('UPCOMING','RUNNING') AND (e.ends_at IS NULL OR e.ends_at>$4)
)
SELECT e.id,e.name,g.code
 FROM (SELECT event_id FROM history UNION SELECT event_id FROM followed UNION SELECT event_id FROM personal) eligible
 JOIN tournament_event e ON e.id=eligible.event_id AND e.status<>'CANCELLED'
 JOIN game g ON g.id=e.game_id
 JOIN esport_match m ON m.event_id=e.id AND m.status NOT IN ('CANCELLED','FORFEIT')
 LEFT JOIN followed f ON f.event_id=e.id
 LEFT JOIN personal pp ON pp.event_id=e.id
 WHERE ($2::text='' OR g.code=$2)
 GROUP BY e.id,g.code,f.event_id,pp.event_id
 HAVING count(DISTINCT NULLIF(m.playoff_round,''))>=2 OR f.event_id IS NOT NULL OR pp.event_id IS NOT NULL
 ORDER BY (f.event_id IS NOT NULL) DESC,max(m.scheduled_at) DESC NULLS LAST,e.id LIMIT 40`

func (r *ScoringRepository) PlayoffEvents(ctx context.Context, s scoring.PlayoffScope) ([]scoring.PlayoffEvent, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, playoffEvents, s.User.Value, string(s.Game), chatValue(s.Chat), s.Now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.PlayoffEvent, error) {
		var e scoring.PlayoffEvent
		err := row.Scan(&e.ID.Value, &e.Name, &e.Game)
		return e, err
	})
}

func (r *ScoringRepository) PersonalPlayoffs(ctx context.Context, user common.UserID, game competition.GameCode, id *common.ChatID) ([]scoring.PlayoffMatch, error) {
	b, err := r.PlayoffBoard(ctx, scoring.PlayoffScope{User: user, Game: game, Chat: id, Now: time.Now()})
	return b.Matches, err
}

func (r *ScoringRepository) PlayoffBoard(ctx context.Context, s scoring.PlayoffScope) (scoring.PlayoffBoard, error) {
	events, err := r.PlayoffEvents(ctx, s)
	if err != nil {
		return scoring.PlayoffBoard{}, err
	}
	board := scoring.PlayoffBoard{Events: events}
	for _, event := range events {
		if s.Event != (common.EventID{}) && s.Event != event.ID {
			continue
		}
		board.Selected = event.ID
		s.Event = event.ID
		board.Matches, err = r.playoffMatches(ctx, s)
		if err == nil {
			board.Final, err = r.playoffPrediction(ctx, s, false)
		}
		break
	}
	return board, err
}

const playoffRows = `
WITH links AS (
 SELECT DISTINCT ON (m.id) m.id,p.telegram_message_id,p.topic_id,p.closes_at,
 (` + pollTeamsReversed + `) AS reversed
 ` + openPollJoins + visiblePollSubscription + `
 AND p.chat_id=$3 AND p.chat_id<0 AND m.event_id=$4 AND p.closes_at=m.scheduled_at
 ORDER BY m.id,p.closes_at,p.id
), rounds AS (
 SELECT m.*,es.name AS stage,
  min(m.scheduled_at) OVER(PARTITION BY m.playoff_round) AS round_start
 FROM esport_match m JOIN event_stage es ON es.id=m.stage_id AND es.event_id=m.event_id
 WHERE m.event_id=$4 AND m.status NOT IN ('CANCELLED','FORFEIT')
 AND (m.playoff_round<>'' OR ` + majorStageName + ` IN ('playoff','playoffs'))
)
SELECT e.name,m.stage,m.playoff_round,m.playoff_slot,m.series_kind,m.series_size,
 COALESCE(CASE WHEN l.reversed THEN t2.name ELSE t1.name END,''),
 COALESCE(CASE WHEN l.reversed THEN t1.name ELSE t2.name END,''),m.scheduled_at,
 CASE WHEN l.reversed THEN pick.second_score ELSE pick.first_score END,
 CASE WHEN l.reversed THEN pick.first_score ELSE pick.second_score END,
 CASE WHEN m.status='FINISHED' THEN m.first_score END,
 CASE WHEN m.status='FINISHED' THEN m.second_score END,
 pick.points,COALESCE(pick.corrected,false),l.telegram_message_id,l.topic_id,l.closes_at
 FROM rounds m JOIN tournament_event e ON e.id=m.event_id
 LEFT JOIN links l ON l.id=m.id
 LEFT JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
 LEFT JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
 LEFT JOIN team t1 ON t1.id=mt1.team_id
 LEFT JOIN team t2 ON t2.id=mt2.team_id
 LEFT JOIN LATERAL (
 SELECT ` + userBetFirstScore + ` AS first_score,` + userBetSecondScore + ` AS second_score,
 CASE WHEN ms.poll_id IS NOT NULL AND p.status='CLOSED' AND m.status='FINISHED' THEN COALESCE(a.points,0) END AS points,
 ms.revision>1 AS corrected
 FROM match_poll p JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1
 JOIN poll_option po ON po.poll_id=p.id AND po.option_index=v.option_index
 LEFT JOIN match_settlement ms ON ms.poll_id=p.id
 LEFT JOIN score_award a ON a.poll_id=p.id AND a.user_id=v.user_id
 WHERE p.match_id=m.id AND p.status<>'CANCELLED' AND ($3::bigint IS NULL OR p.chat_id=$3)
 AND ` + matchingPollSides + ` ORDER BY v.voted_at DESC,p.id LIMIT 1
 ) pick ON true
 ORDER BY (m.playoff_round IN ('grand_final','final')),m.round_start NULLS LAST,
 m.playoff_round,m.playoff_slot,m.scheduled_at,m.id LIMIT 128`

func (r *ScoringRepository) playoffMatches(ctx context.Context, s scoring.PlayoffScope) ([]scoring.PlayoffMatch, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, playoffRows, s.User.Value, s.Now, chatValue(s.Chat), s.Event.Value)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.PlayoffMatch, error) {
		var m scoring.PlayoffMatch
		var pf, ps, af, as *int
		var msg, topic *int64
		if err := row.Scan(&m.Event, &m.Stage, &m.Round.Code, &m.Round.Slot, &m.Format.Kind, &m.Format.Size, &m.First, &m.Second, &m.StartsAt, &pf, &ps, &af, &as, &m.Points, &m.Corrected, &msg, &topic, &m.ClosesAt); err != nil {
			return m, err
		}
		if pf != nil && ps != nil {
			m.Predicted = &competition.MatchScore{First: *pf, Second: *ps}
		}
		if af != nil && as != nil {
			m.Actual = &competition.MatchScore{First: *af, Second: *as}
		}
		if s.Chat != nil && msg != nil {
			m.PollURL = common.TelegramMessageURL(s.Chat.Value, msg, topic)
		}
		return m, nil
	})
}
