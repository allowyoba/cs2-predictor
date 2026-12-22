package postgres

import (
	"context"
	"errors"
	"strconv"
	"time"

	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var _ scoring.DuelRepository = (*ScoringRepository)(nil)

func (r *ScoringRepository) DuelOptions(ctx context.Context, id common.ChatID, now time.Time) ([]scoring.DuelOption, error) {
	return r.duelOptions(ctx, id, now, " LIMIT "+strconv.Itoa(scoring.DuelPickLimit))
}

const duelOpen = openPollJoins + visiblePollSubscription + ` AND p.chat_id=$1 AND p.closes_at=m.scheduled_at`

func (r *ScoringRepository) duelOptions(ctx context.Context, id common.ChatID, now time.Time, suffix string) ([]scoring.DuelOption, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
 SELECT p.id,m.event_id,e.name,
 CASE WHEN p.first_team_id=mt2.team_id THEN t2.name ELSE t1.name END,
 CASE WHEN p.first_team_id=mt2.team_id THEN t1.name ELSE t2.name END,p.closes_at
 `+duelOpen+` ORDER BY p.closes_at,p.id`+suffix, id.Value, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.DuelOption, error) {
		var o scoring.DuelOption
		err := row.Scan(&o.Poll.Value, &o.EventID.Value, &o.Event, &o.First, &o.Second, &o.ClosesAt)
		return o, err
	})
}

func (r *ScoringRepository) CreateDuel(ctx context.Context, id common.ChatID, host common.UserID, selection scoring.DuelSelection, now time.Time) (common.RequestID, error) {
	var invite common.RequestID
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		// Serialize repeated taps by the same sender.
		if err := ex.QueryRow(ctx, `SELECT id FROM telegram_user WHERE id=$1 FOR UPDATE`, host.Value).Scan(new(int64)); err != nil {
			return err
		}
		zone, err := r.chatTimezone(ctx, id)
		if err != nil {
			return err
		}
		options, err := r.duelOptions(ctx, id, now, " FOR SHARE OF p,m")
		if err != nil {
			return err
		}
		plan, err := selection.Plan(options, zone, now)
		if err != nil {
			return err
		}
		polls := make([]uuid.UUID, len(plan.Polls))
		for i, key := range plan.Polls {
			polls[i] = key.Value
		}
		var event, start, end any
		switch selection.Scope {
		case scoring.DuelEvent:
			event = plan.Event.Value
		case scoring.DuelDay:
			start, end = plan.Start, plan.End
		}
		err = ex.QueryRow(ctx, `
 SELECT id FROM player_duel WHERE chat_id=$1 AND host_id=$2 AND scope=$3
 AND guest_id IS NULL AND revoked_at IS NULL AND expires_at>$4 AND initial_polls=$5
 AND day_start IS NOT DISTINCT FROM $6 AND event_id IS NOT DISTINCT FROM $7 LIMIT 1`,
			id.Value, host.Value, string(selection.Scope), now, polls, start, event).Scan(&invite.Value)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		invite = common.NewRequestID()
		_, err = ex.Exec(ctx, `INSERT INTO player_duel(id,chat_id,host_id,scope,day_start,day_end,zone,event_id,initial_polls,created_at,expires_at)
  VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, invite.Value, id.Value, host.Value, string(selection.Scope), start, end, zone.String(), event, polls, now, plan.Expires)
		return err
	})
	return invite, err
}

const duelVisible = ` d.id=$1 AND d.revoked_at IS NULL AND
 ((d.guest_id IS NULL AND d.expires_at>$3) OR (d.guest_id IS NOT NULL AND $2 IN (d.host_id,d.guest_id)))`

func (r *ScoringRepository) DuelSeat(ctx context.Context, id common.RequestID, user common.UserID, now time.Time) (scoring.DuelSeat, error) {
	var seat scoring.DuelSeat
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT d.chat_id,d.host_id,COALESCE(d.guest_id,0)
 FROM player_duel d JOIN telegram_chat c ON c.id=d.chat_id AND c.active WHERE `+duelVisible, id.Value, user.Value, now).Scan(&seat.Chat.Value, &seat.Host.Value, &seat.Guest.Value)
	return seat, duelErr(err)
}

func duelErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return scoring.ErrDuelUnavailable
	}
	return err
}

func (r *ScoringRepository) RevokeDuel(ctx context.Context, id common.RequestID, host common.UserID) error {
	var done bool
	err := executor(ctx, r.pool).QueryRow(ctx, `UPDATE player_duel SET revoked_at=now()
 WHERE id=$1 AND host_id=$2 AND guest_id IS NULL AND revoked_at IS NULL RETURNING true`, id.Value, host.Value).Scan(&done)
	return duelErr(err)
}

func (r *ScoringRepository) AcceptDuel(ctx context.Context, id common.RequestID, guest common.UserID, now time.Time) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		var chat common.ChatID
		var initial []uuid.UUID
		err := ex.QueryRow(ctx, `SELECT chat_id,initial_polls FROM player_duel
  WHERE id=$1 AND guest_id IS NULL AND revoked_at IS NULL AND host_id<>$2
  AND expires_at>$3 AND created_at<=$3 FOR UPDATE`, id.Value, guest.Value, now).Scan(&chat.Value, &initial)
		if err != nil {
			return duelErr(err)
		}
		// Recheck the whole invitation, including earlier starts and unsubscribed polls.
		rows, err := ex.Query(ctx, `SELECT p.id `+duelOpen+`
  AND EXISTS(SELECT 1 FROM player_duel d WHERE d.id=$3 AND `+duelScopeSQL+`)
  ORDER BY p.closes_at,p.id FOR SHARE OF p,m`, chat.Value, now, id.Value)
		if err != nil {
			return err
		}
		eligible, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		available := make(map[uuid.UUID]bool, len(eligible))
		for _, poll := range eligible {
			available[poll] = true
		}
		for _, poll := range initial {
			if !available[poll] {
				return scoring.ErrDuelUnavailable
			}
		}
		_, err = ex.Exec(ctx, `UPDATE player_duel SET guest_id=$2,accepted_at=$3,initial_polls=$4 WHERE id=$1`, id.Value, guest.Value, now, eligible)
		return err
	})
}

const duelScopeSQL = ` ( (d.scope='picks' AND p.id=ANY(d.initial_polls))
 OR (d.scope='event' AND m.event_id=d.event_id)
 OR (d.scope='day' AND p.closes_at>=d.day_start AND p.closes_at<d.day_end) )`
