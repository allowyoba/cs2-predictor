package postgres

import (
	"context"
	"encoding/json"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// The unsettled half of somebody's record, and their medals per chat.

// ActivePredictions lists votes on matches still to be played, soonest
// first. A match with no published time sorts last: it is real, it is just
// not scheduled, and putting it first would push the matches somebody can
// plan around off the screen.
func (r *ScoringRepository) ActivePredictions(ctx context.Context, userID common.UserID, limit int) ([]scoring.ActivePrediction, error) {
	return r.ScopedActivePredictions(ctx, userID, "", nil, limit)
}

func (r *ScoringRepository) ScopedActivePredictions(ctx context.Context, userID common.UserID, game competition.GameCode, chatID *common.ChatID, limit int) ([]scoring.ActivePrediction, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT p.id,c.id, c.title, COALESCE(c.stream_language, ''), c.locale,
		       g.code, e.name,
		       m.scheduled_at, p.closes_at,
	       p.telegram_message_id, p.topic_id, m.status,
	       (p.status='OPEN' AND p.closes_at>now() AND m.status IN ('NOT_STARTED','POSTPONED')
	        AND (m.actual_started_at IS NULL OR m.actual_started_at > now())),
		       COALESCE(team1.name, ''), COALESCE(team2.name, ''),
		       CASE WHEN p.first_team_id=t2.team_id AND p.second_team_id=t1.team_id THEN po.second_score ELSE po.first_score END,
 CASE WHEN p.first_team_id=t2.team_id AND p.second_team_id=t1.team_id THEN po.first_score ELSE po.second_score END,
		       (SELECT jsonb_agg(jsonb_build_object('url', ms.url, 'language', ms.language,
		                                            'main', ms.main, 'official', ms.official)
		                         ORDER BY ms.official DESC, ms.main DESC, ms.url)
		          FROM match_stream ms WHERE ms.match_id = m.id)
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN telegram_chat c ON c.id = p.chat_id AND c.active
		  JOIN poll_option po ON po.poll_id = v.poll_id AND po.option_index = v.option_index
		  JOIN esport_match m ON m.id = p.match_id
		  JOIN tournament_event e ON e.id = m.event_id
		  JOIN game g ON g.id = e.game_id
		  LEFT JOIN match_team t1 ON t1.match_id = m.id AND t1.position = 1
		  LEFT JOIN match_team t2 ON t2.match_id = m.id AND t2.position = 2
		  LEFT JOIN team team1 ON team1.id = t1.team_id
		  LEFT JOIN team team2 ON team2.id = t2.team_id
		 WHERE v.user_id = $1
		   AND p.status <> 'CANCELLED' AND `+pollTeamsMatch+`
		   AND ($3::text = '' OR g.code = $3)
		   AND ($4::bigint IS NULL OR p.chat_id = $4)
		   AND (m.status IN ('NOT_STARTED', 'RUNNING')
		        OR (m.status='POSTPONED' AND m.scheduled_at > now() AND m.actual_started_at IS NULL))
		   AND (
		     EXISTS (SELECT 1 FROM event_subscription es
		             WHERE es.chat_id=p.chat_id AND es.event_id=m.event_id AND es.active)
		     OR EXISTS (
		       SELECT 1 FROM target_follow_match fm
		       JOIN target_subscription ts ON ts.id=fm.subscription_id
		       WHERE fm.match_id=m.id AND ts.chat_id=p.chat_id AND `+currentRecordedFollow+`
		     )
		   )
		   AND EXISTS (SELECT 1 FROM chat_enabled_game ceg
		                WHERE ceg.chat_id = p.chat_id AND ceg.game_id = e.game_id)
		 ORDER BY m.scheduled_at ASC NULLS LAST, p.id
		 LIMIT $2`, userID.Value, limit, string(game), chatValue(chatID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.ActivePrediction
	for rows.Next() {
		var row scoring.ActivePrediction
		var streamLanguage, locale string
		var predictedFirst, predictedSecond int
		var streamsRaw []byte
		if err := rows.Scan(&row.PollID.Value, &row.ChatID.Value, &row.ChatTitle, &streamLanguage, &locale,
			&row.Game, &row.EventName, &row.ScheduledAt, &row.ClosesAt,
			&row.PollMessageID, &row.PollTopicID, &row.Status, &row.VotingOpen,
			&row.FirstTeamName, &row.SecondTeamName,
			&predictedFirst, &predictedSecond, &streamsRaw); err != nil {
			return nil, err
		}
		row.Live = row.Status == competition.MatchRunning
		row.PredictedScore = competition.MatchScore{First: predictedFirst, Second: predictedSecond}
		row.StreamURL = streamFor(streamsRaw, streamLanguage, locale)
		out = append(out, row)
	}
	return out, rows.Err()
}

// streamFor picks the broadcast this chat would be shown, reusing the
// domain's own rule rather than a second one written here: the same
// language preference the poll's stream line follows, and never an
// unofficial channel.
func streamFor(raw []byte, streamLanguage, locale string) string {
	if len(raw) == 0 {
		return ""
	}
	var streams []competition.Stream
	if err := json.Unmarshal(raw, &streams); err != nil {
		return ""
	}
	settings := chat.Settings{
		Locale:         common.LocaleFrom(locale),
		StreamLanguage: common.LocaleFrom(streamLanguage),
	}
	if stream, ok := (competition.Match{Streams: streams}).StreamFor(settings.StreamLocale()); ok {
		return stream.URL
	}
	return ""
}

// UserMedals lists the placings the bot has already awarded, newest
// first. Read rather than recomputed: a medal is a decision that was made
// at the time, and rebuilding it from today's standings would quietly
// rewrite history whenever the scoring changed.
func (r *ScoringRepository) UserMedals(ctx context.Context, userID common.UserID) ([]scoring.EventMedal, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT c.id, c.title, e.name, g.code, em.place, em.awarded_at
		  FROM event_medal em
		  JOIN telegram_chat c ON c.id = em.chat_id
		  JOIN tournament_event e ON e.id = em.event_id
		  JOIN game g ON g.id = e.game_id
		 WHERE em.user_id = $1
		 ORDER BY em.awarded_at DESC, em.place`, userID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.EventMedal
	for rows.Next() {
		var medal scoring.EventMedal
		if err := rows.Scan(&medal.ChatID.Value, &medal.ChatTitle, &medal.EventName,
			&medal.Game, &medal.Place, &medal.AwardedAt); err != nil {
			return nil, err
		}
		out = append(out, medal)
	}
	return out, rows.Err()
}
