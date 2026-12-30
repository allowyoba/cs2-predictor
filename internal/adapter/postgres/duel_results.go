package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

const duelHeader = `
 SELECT d.id,d.chat_id,d.host_id,COALESCE(d.guest_id,0),d.scope,d.zone,
 COALESCE(d.day_start,d.created_at),d.created_at,d.expires_at,COALESCE(e.name,''),
 COALESCE(NULLIF(h.nickname,''),NULLIF(h.display_name,'Telegram user '||h.id),''),
 COALESCE(NULLIF(g.nickname,''),NULLIF(g.display_name,'Telegram user '||g.id),''),
 COALESCE(e.status IN ('FINISHED','CANCELLED'),false) OR COALESCE(d.day_end<=$3,false)
 FROM player_duel d JOIN telegram_chat c ON c.id=d.chat_id AND c.active
 JOIN telegram_user h ON h.id=d.host_id LEFT JOIN telegram_user g ON g.id=d.guest_id
 LEFT JOIN tournament_event e ON e.id=d.event_id
`

func readDuel(row pgx.Row) (scoring.Duel, error) {
	var d scoring.Duel
	err := row.Scan(&d.ID.Value, &d.Chat.Value, &d.Host.Value, &d.Guest.Value, &d.Scope, &d.Zone,
		&d.Start, &d.Created, &d.Expires, &d.Event, &d.HostName, &d.GuestName, &d.Finished)
	return d, duelErr(err)
}

func (r *ScoringRepository) Duels(ctx context.Context, chat common.ChatID, user common.UserID, now time.Time, page int) ([]scoring.DuelSummary, error) {
	if page < 0 || page > 10000 {
		return nil, scoring.ErrDuelUnavailable
	}
	rows, err := executor(ctx, r.pool).Query(ctx, duelHeader+`
 WHERE d.chat_id=$1 AND $2 IN (d.host_id,d.guest_id) AND d.revoked_at IS NULL
 AND (d.guest_id IS NOT NULL OR d.expires_at>$3)
 ORDER BY d.created_at DESC,d.id LIMIT $4 OFFSET $5`, chat.Value, user.Value, now, scoring.DuelHistoryPage+1, page*scoring.DuelHistoryPage)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.DuelSummary, error) {
		d, err := readDuel(row)
		return d.DuelSummary, err
	})
}

func (r *ScoringRepository) Duel(ctx context.Context, id common.RequestID, user common.UserID, now time.Time) (scoring.Duel, error) {
	ex := executor(ctx, r.pool)
	d, err := readDuel(ex.QueryRow(ctx, duelHeader+` WHERE `+duelVisible, id.Value, user.Value, now))
	if err != nil {
		return scoring.Duel{}, err
	}
	rows, err := ex.Query(ctx, duelMatches, d.Chat.Value, now, id.Value, d.Host.Value, d.Guest.Value)
	if err != nil {
		return scoring.Duel{}, err
	}
	d.Matches, err = pgx.CollectRows(rows, readDuelMatch)
	if err != nil {
		return scoring.Duel{}, err
	}
	if d.Guest.Value == 0 && len(d.Matches) == 0 {
		return scoring.Duel{}, scoring.ErrDuelUnavailable
	}
	d.Finished = d.Guest.Value > 0 && (d.Scope == scoring.DuelPicks || d.Finished)
	for _, m := range d.Matches {
		if m.Actual == nil {
			d.Finished = false
			break
		}
	}
	return d, nil
}

func readDuelMatch(row pgx.CollectableRow) (scoring.DuelMatch, error) {
	var m scoring.DuelMatch
	var hf, hs, gf, gs, af, as *int
	err := row.Scan(&m.First, &m.Second, &m.ClosesAt, &m.MessageID, &m.TopicID, &m.Closed, &m.Corrected,
		&hf, &hs, &gf, &gs, &af, &as, &m.HostPoints, &m.GuestPoints)
	score := func(f, s *int) *competition.MatchScore {
		if f == nil || s == nil {
			return nil
		}
		return &competition.MatchScore{First: *f, Second: *s}
	}
	m.Host, m.Guest, m.Actual = score(hf, hs), score(gf, gs), score(af, as)
	return m, err
}

// Do not join either player's vote before closure. Keep the original poll order.
const duelMatches = `
 WITH available AS (
 SELECT p.id,p.telegram_message_id,p.topic_id ` + eligibleDuelPolls + `
 )
 SELECT ` + pollTeamNames + `,
 p.closes_at,link.telegram_message_id,link.topic_id,p.status='CLOSED',COALESCE(ms.revision>1,false),
 ho.first_score,ho.second_score,go_.first_score,go_.second_score,
 CASE WHEN ms.poll_id IS NOT NULL THEN CASE WHEN ` + pollTeamsReversed + ` THEN m.second_score ELSE m.first_score END END,
 CASE WHEN ms.poll_id IS NOT NULL THEN CASE WHEN ` + pollTeamsReversed + ` THEN m.first_score ELSE m.second_score END END,
 COALESCE(ha.points,0),COALESCE(ga.points,0)
 FROM player_duel d
 JOIN match_poll p ON p.chat_id=d.chat_id AND p.status IN ('OPEN','CLOSED')
 LEFT JOIN available link ON link.id=p.id
 JOIN esport_match m ON m.id=p.match_id AND m.status NOT IN ('CANCELLED','FORFEIT')
 JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1 JOIN team t1 ON t1.id=mt1.team_id
 JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2 JOIN team t2 ON t2.id=mt2.team_id
 LEFT JOIN prediction_vote hv ON p.status='CLOSED' AND d.accepted_at IS NOT NULL AND hv.poll_id=p.id AND hv.user_id=d.host_id
 LEFT JOIN prediction_vote gv ON p.status='CLOSED' AND d.accepted_at IS NOT NULL AND gv.poll_id=p.id AND gv.user_id=d.guest_id
 LEFT JOIN poll_option ho ON ho.poll_id=hv.poll_id AND ho.option_index=hv.option_index
 LEFT JOIN poll_option go_ ON go_.poll_id=gv.poll_id AND go_.option_index=gv.option_index
 LEFT JOIN match_settlement ms ON ms.poll_id=p.id AND p.status='CLOSED' AND d.accepted_at IS NOT NULL AND m.status='FINISHED'
 LEFT JOIN score_award ha ON ha.poll_id=ms.poll_id AND ha.user_id=hv.user_id
 LEFT JOIN score_award ga ON ga.poll_id=ms.poll_id AND ga.user_id=gv.user_id
 WHERE d.id=$3 AND d.chat_id=$1 AND d.host_id=$4 AND COALESCE(d.guest_id,0)=$5 AND d.revoked_at IS NULL
 AND ` + duelScopeSQL + ` AND ` + matchingPollSides + `
 AND p.closes_at>COALESCE(d.accepted_at,$2)
 AND (m.actual_started_at IS NULL OR m.actual_started_at>COALESCE(d.accepted_at,$2))
 AND ((d.guest_id IS NULL AND d.expires_at>$2 AND link.id IS NOT NULL
       AND d.initial_polls <@ ARRAY(SELECT id FROM available))
   OR (d.guest_id IS NOT NULL AND (p.id=ANY(d.initial_polls) OR (p.published_at>=d.accepted_at AND p.telegram_message_id>0))))
 ORDER BY p.closes_at,p.id`
