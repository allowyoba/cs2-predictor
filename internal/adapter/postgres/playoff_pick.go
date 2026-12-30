package postgres

import (
	"context"
	"errors"
	"slices"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var _ scoring.PlayoffWriter = (*ScoringRepository)(nil)

func (r *ScoringRepository) savedFinal(ctx context.Context, s scoring.PlayoffScope) (*scoring.SavedFinal, error) {
	var p scoring.SavedFinal
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT p.winner_id,a.name,p.other_id,b.name,p.picked_at,p.deadline,p.revision
 FROM playoff_pick p JOIN team a ON a.id=p.winner_id JOIN team b ON b.id=p.other_id
 WHERE p.user_id=$1 AND p.event_id=$2`, s.User.Value, s.Event.Value).Scan(&p.Winner.ID.Value, &p.Winner.Name, &p.Other.ID.Value, &p.Other.Name, &p.PickedAt, &p.Deadline, &p.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}

func (r *ScoringRepository) finalsActive(ctx context.Context, s scoring.PlayoffScope, lock bool) (bool, error) {
	q := `SELECT e.id FROM tournament_event e `
	guard := " FOR UPDATE OF e"
	if s.Chat != nil && s.Chat.Value < 0 {
		q += `JOIN event_subscription sub ON sub.event_id=e.id AND sub.chat_id=$3 AND sub.active
  JOIN telegram_chat c ON c.id=sub.chat_id AND c.active
  JOIN chat_enabled_game g ON g.chat_id=c.id AND g.game_id=e.game_id `
		guard += " FOR SHARE OF sub,c,g"
	}
	q += `WHERE e.id=$1 AND e.status IN ('UPCOMING','RUNNING') AND (e.ends_at IS NULL OR e.ends_at>$2)`
	args := []any{s.Event.Value, s.Now}
	if s.Chat != nil && s.Chat.Value < 0 {
		args = append(args, s.Chat.Value)
	}
	if lock {
		q += guard
	}
	var id uuid.UUID
	err := executor(ctx, r.pool).QueryRow(ctx, q, args...).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (r *ScoringRepository) knockoutMatches(ctx context.Context, s scoring.PlayoffScope, lock bool) ([]scoring.KnockoutMatch, error) {
	guard := ""
	if lock {
		guard = " FOR SHARE"
	}
	// The same scope and lock cover fixture changes and partial pairings.
	q := `WITH fixtures AS (
 SELECT m.id,m.playoff_round,m.status,m.scheduled_at,m.actual_started_at,m.first_score,m.second_score
 FROM esport_match m JOIN event_stage es ON es.id=m.stage_id AND es.event_id=m.event_id
 WHERE m.event_id=$1 AND (m.playoff_round<>'' OR ` + majorStageName + ` IN ('playoff','playoffs'))
 ORDER BY m.id` + guard + `), sides AS (
 SELECT mt.match_id,mt.position,t.id,t.name FROM match_team mt JOIN team t ON t.id=mt.team_id
 WHERE mt.match_id IN (SELECT id FROM fixtures) ORDER BY mt.match_id,mt.position` + guard + `)
 SELECT m.playoff_round,m.status,m.scheduled_at,m.actual_started_at,
   a.id,COALESCE(a.name,''),b.id,COALESCE(b.name,''),m.first_score,m.second_score
 FROM fixtures m LEFT JOIN sides a ON a.match_id=m.id AND a.position=1
 LEFT JOIN sides b ON b.match_id=m.id AND b.position=2`
	rows, err := executor(ctx, r.pool).Query(ctx, q, s.Event.Value)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.KnockoutMatch, error) {
		var m scoring.KnockoutMatch
		var a, b *uuid.UUID
		var first, second *int
		if err := row.Scan(&m.Code, &m.Status, &m.Scheduled, &m.Started, &a, &m.First.Name, &b, &m.Second.Name, &first, &second); err != nil {
			return m, err
		}
		if a != nil {
			m.First.ID.Value = *a
		}
		if b != nil {
			m.Second.ID.Value = *b
		}
		if first != nil && second != nil {
			m.Result = &competition.MatchScore{First: *first, Second: *second}
		}
		return m, nil
	})
}

func (r *ScoringRepository) playoffPrediction(ctx context.Context, s scoring.PlayoffScope, lock bool) (*scoring.FinalPrediction, error) {
	active, err := r.finalsActive(ctx, s, lock)
	if err != nil {
		return nil, err
	}
	if lock && !active {
		return nil, scoring.ErrPlayoffChanged
	}
	saved, err := r.savedFinal(ctx, s)
	if err != nil {
		return nil, err
	}
	ms, err := r.knockoutMatches(ctx, s, lock)
	if err != nil {
		return nil, err
	}
	final := scoring.TournamentFinal(s.Event, ms, saved, s.Now, active)
	return &final, nil
}

func (r *ScoringRepository) SavePlayoffPick(ctx context.Context, s scoring.PlayoffScope, c scoring.PlayoffChoice) error {
	if s.Event == (common.EventID{}) || s.User.Value <= 0 || s.Now.IsZero() || s.Chat != nil && s.Chat.Value >= 0 && s.Chat.Value != s.User.Value {
		return scoring.ErrPlayoffChanged
	}
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		events, err := r.PlayoffEvents(ctx, s)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(events, func(e scoring.PlayoffEvent) bool { return e.ID == s.Event }) {
			return scoring.ErrPlayoffChanged
		}
		final, err := r.playoffPrediction(ctx, s, true)
		if err != nil {
			return err
		}
		if !final.Accepts(c) {
			return scoring.ErrPlayoffChanged
		}
		ex := executor(ctx, r.pool)
		if err := ensureUser(ctx, ex, s.User); err != nil {
			return err
		}
		revision := 0
		if final.Saved != nil {
			revision = final.Saved.Revision
		}
		tag, err := ex.Exec(ctx, `WITH instant AS (SELECT clock_timestamp() AS ts)
   INSERT INTO playoff_pick(user_id,event_id,winner_id,other_id,picked_at,deadline,revision)
   SELECT $1,$2,$3,$4,ts,$5,1 FROM instant WHERE ts<$5
   ON CONFLICT(user_id,event_id) DO UPDATE SET winner_id=excluded.winner_id, other_id=excluded.other_id,
     picked_at=excluded.picked_at, deadline=excluded.deadline, revision=playoff_pick.revision+1
   WHERE playoff_pick.revision=$6 AND excluded.picked_at<playoff_pick.deadline`,
			s.User.Value, s.Event.Value, c.Winner.Value, c.Other.Value, final.Deadline, revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return scoring.ErrPlayoffChanged
		}
		return nil
	})
}
