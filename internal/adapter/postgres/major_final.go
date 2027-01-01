package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

const majorStageName = "regexp_replace(lower(btrim(es.name)), '[^a-z0-9]', '', 'g')"
const majorQualifyingStageKeys = "'stage1','stage01','stagei','stage2','stage02','stageii'"
const majorStage3Keys = "'stage3','stage03','stageiii'"
const majorPlayoffStageKeys = "'playoffs','playoff','quarterfinals','quarterfinal','semifinals','semifinal','final','grandfinal','thirdplace','thirdplacedecider'"
const majorFinalStageKeys = majorStage3Keys + "," + majorPlayoffStageKeys
const majorPlayoffs = "(" + majorStageName + " IN (" + majorPlayoffStageKeys + "))"
const majorStageThree = "(" + majorStageName + " IN (" + majorStage3Keys + `) AND EXISTS (
 SELECT FROM tournament_event ev JOIN game gm ON gm.id=ev.game_id WHERE ev.id=m.event_id AND gm.code='CS2'))`
const majorFinalStages = "(" + majorPlayoffs + " OR " + majorStageThree + ")"

const majorStageUnmapped = "(es.id IS NULL OR (" + majorStageName + " NOT IN (" + majorQualifyingStageKeys + "," + majorFinalStageKeys + `)
 AND lower(btrim(es.name)) !~ '^(group( stage| [a-z0-9])?|swiss stage|.*qualifiers?|.*qualification|.*rmr)$'))`
const majorPollPending = "(" + majorFinalStages + " AND p.id IS NOT NULL AND m.status='FINISHED' AND ms.poll_id IS NULL)"
const majorFinalBlockerFrom = `
 FROM esport_match m LEFT JOIN event_stage es ON es.id=m.stage_id AND es.event_id=m.event_id
 LEFT JOIN match_poll p ON p.match_id=m.id AND p.chat_id=$1 AND p.status <> 'CANCELLED'
 LEFT JOIN match_settlement ms ON ms.poll_id=p.id
 WHERE m.event_id=$2 AND m.status NOT IN ('CANCELLED','POSTPONED') AND (` + majorStageUnmapped + " OR " + majorPollPending + ")"

func (r *ChatRepository) MajorFinalEnabled(ctx context.Context, chatID common.ChatID, eventID common.EventID) (bool, error) {
	var enabled bool
	err := executor(ctx, r.pool).QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM major_final_setting WHERE chat_id=$1 AND event_id=$2)", chatID.Value, eventID.Value).Scan(&enabled)
	return enabled, err
}

func (r *ChatRepository) SetMajorFinalEnabled(ctx context.Context, chatID common.ChatID, eventID common.EventID, enabled bool) error {
	query := "DELETE FROM major_final_setting WHERE chat_id=$1 AND event_id=$2"
	if enabled {
		query = "INSERT INTO major_final_setting(chat_id,event_id) VALUES ($1,$2) ON CONFLICT DO NOTHING"
	}
	_, err := executor(ctx, r.pool).Exec(ctx, query, chatID.Value, eventID.Value)
	return err
}

func (r *ChatRepository) MajorFinalLayout(ctx context.Context, chatID common.ChatID, eventID common.EventID) (scoring.MajorFinalLayout, error) {
	var layout int
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT COALESCE((SELECT CASE WHEN final_focus THEN 2 WHEN full_lists THEN 1 ELSE 0 END
		 FROM major_final_setting WHERE chat_id=$1 AND event_id=$2), 0)`, chatID.Value, eventID.Value).Scan(&layout)
	return scoring.MajorFinalLayout(layout), err
}

func (r *ChatRepository) SetMajorFinalLayout(ctx context.Context, chatID common.ChatID, eventID common.EventID, layout scoring.MajorFinalLayout) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, "UPDATE major_final_setting SET full_lists=$3, final_focus=$4 WHERE chat_id=$1 AND event_id=$2",
		chatID.Value, eventID.Value, layout == scoring.MajorFinalFull, layout == scoring.MajorFinalFocus)
	return tag.RowsAffected() == 1, err
}

func (r *ChatRepository) MajorFinalReady(ctx context.Context, chatID common.ChatID, eventID common.EventID) (bool, error) {
	var ready bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM esport_match m JOIN event_stage es ON es.id=m.stage_id AND es.event_id=m.event_id
			 WHERE m.event_id=$2 AND `+majorStageName+` IN (`+majorPlayoffStageKeys+`)
			 AND m.status='FINISHED')
		AND NOT EXISTS (SELECT 1 `+majorFinalBlockerFrom+`)`, chatID.Value, eventID.Value).Scan(&ready)
	return ready, err
}

func (r *ChatRepository) MajorFinalBlockers(ctx context.Context, chatID common.ChatID, eventID common.EventID) ([]scoring.MajorFinalBlocker, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT COALESCE(es.name, ''), m.external_id, CASE WHEN NOT p.telegram_message_missing THEN p.telegram_message_id END, p.topic_id, `+majorStageUnmapped+majorFinalBlockerFrom+`
		ORDER BY m.scheduled_at NULLS LAST, m.id LIMIT 15`, chatID.Value, eventID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.MajorFinalBlocker
	for rows.Next() {
		var blocker scoring.MajorFinalBlocker
		if err := rows.Scan(&blocker.Stage, &blocker.Match, &blocker.PollMessageID, &blocker.TopicID, &blocker.Unmapped); err != nil {
			return nil, err
		}
		out = append(out, blocker)
	}
	return out, rows.Err()
}

func (r *ChatRepository) ReplaceFinalMVPs(ctx context.Context, chatID common.ChatID, eventID common.EventID, winners []common.UserID) error {
	ex := executor(ctx, r.pool)
	if _, err := ex.Exec(ctx, "DELETE FROM major_final_award WHERE chat_id=$1 AND event_id=$2", chatID.Value, eventID.Value); err != nil {
		return err
	}
	for _, winner := range winners {
		if _, err := ex.Exec(ctx, "INSERT INTO major_final_award(chat_id,event_id,user_id) VALUES ($1,$2,$3)", chatID.Value, eventID.Value, winner.Value); err != nil {
			return err
		}
	}
	return nil
}

func (r *ChatRepository) FinalMVPs(ctx context.Context, id common.UserID) ([]scoring.FinalMVP, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT e.name, c.title FROM major_final_award a
		 JOIN tournament_event e ON e.id=a.event_id
		 JOIN telegram_chat c ON c.id=a.chat_id
		 WHERE a.user_id=$1 ORDER BY e.ends_at DESC NULLS LAST, e.id, c.id LIMIT 30`, id.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.FinalMVP
	for rows.Next() {
		var m scoring.FinalMVP
		if err := rows.Scan(&m.EventName, &m.ChatTitle); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// New contests require an explicit final and a known start for every scoring match.
func (r *ChatRepository) FinalStageWindow(ctx context.Context, id common.EventID) (scoring.FinalStageWindow, error) {
	var w scoring.FinalStageWindow
	err := executor(ctx, r.pool).QueryRow(ctx, `
    WITH stages AS (
        SELECT m.scheduled_at,m.status,m.actual_started_at,m.playoff_round,
            `+majorPlayoffs+` AS playoffs, `+majorStageThree+` AS third,
            `+majorStageUnmapped+` AS unknown
        FROM esport_match m LEFT JOIN event_stage es ON es.id=m.stage_id AND es.event_id=m.event_id
        WHERE m.event_id=$1 AND m.status<>'CANCELLED'
    )
    SELECT min(scheduled_at) FILTER(WHERE playoffs OR third),
           count(*) FILTER(WHERE playoffs OR third), bool_or(third)
    FROM stages
    HAVING NOT bool_or(unknown)
       AND bool_and(NOT playoffs OR playoff_round<>'')
       AND count(*) FILTER(WHERE playoffs AND playoff_round IN ('grand_final','final'))=1
       AND bool_and(status='NOT_STARTED' AND actual_started_at IS NULL AND scheduled_at IS NOT NULL
           AND scheduled_at>clock_timestamp()) FILTER(WHERE playoffs OR third)`, id.Value).Scan(&w.Deadline, &w.Matches, &w.StageThree)
	if errors.Is(err, pgx.ErrNoRows) {
		return scoring.FinalStageWindow{}, nil
	}
	return w, err
}
