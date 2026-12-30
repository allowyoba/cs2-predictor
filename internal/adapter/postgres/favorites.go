package postgres

import (
	"context"
	"errors"
	"fmt"

	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

var _ subscription.FavoriteRepository = (*ChatRepository)(nil)

const favoriteSelect = `
 SELECT t.id,t.name,g.code,f.team_id IS NOT NULL,ts.team_id IS NOT NULL
 FROM team t JOIN game g ON g.id=t.game_id
 LEFT JOIN favorite_team f ON f.team_id=t.id AND f.user_id=$1
 LEFT JOIN target_subscription ts ON ts.team_id=t.id AND ts.chat_id=$2 AND ts.active`

func readFavorite(row pgx.Row) (subscription.Favorite, error) {
	var item subscription.Favorite
	err := row.Scan(&item.Team.Value, &item.Name, &item.Game, &item.Saved, &item.Subscribed)
	return item, err
}

func (r *ChatRepository) TeamList(ctx context.Context, user common.UserID, id common.ChatID, page int) ([]subscription.Favorite, bool, error) {
	const size = subscription.FavoritePageSize
	rows, err := executor(ctx, r.pool).Query(ctx, `
 WITH recent AS (
  SELECT mt.team_id,max(p.closes_at) AS latest FROM match_poll p
  JOIN match_team mt ON mt.match_id=p.match_id
  WHERE p.chat_id=$2 AND p.telegram_poll_id IS NOT NULL AND p.status IN('OPEN','CLOSED') GROUP BY mt.team_id
 )`+favoriteSelect+`
 LEFT JOIN recent r ON r.team_id=t.id
 WHERE f.team_id IS NOT NULL OR ts.team_id IS NOT NULL OR r.team_id IS NOT NULL
 ORDER BY (f.team_id IS NOT NULL) DESC,(ts.team_id IS NOT NULL) DESC,r.latest DESC NULLS LAST,t.name,t.id
 LIMIT $3 OFFSET $4`, user.Value, id.Value, size+1, page*size)
	if err != nil {
		return nil, false, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (subscription.Favorite, error) { return readFavorite(row) })
	if err != nil {
		return nil, false, err
	}
	return items[:min(len(items), size)], len(items) > size, nil
}

func (r *ChatRepository) TeamChoice(ctx context.Context, user common.UserID, id common.ChatID, team common.TeamID) (*subscription.Favorite, error) {
	item, err := readFavorite(executor(ctx, r.pool).QueryRow(ctx, favoriteSelect+" WHERE t.id=$3", user.Value, id.Value, team.Value))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *ChatRepository) SaveFavorite(ctx context.Context, user common.UserID, team common.TeamID, on bool) error {
	if !on {
		_, err := executor(ctx, r.pool).Exec(ctx, "DELETE FROM favorite_team WHERE user_id=$1 AND team_id=$2", user.Value, team.Value)
		return err
	}
	if err := r.ensureUser(ctx, user); err != nil {
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx, "INSERT INTO favorite_team(user_id,team_id) VALUES($1,$2) ON CONFLICT DO NOTHING", user.Value, team.Value)
	return err
}

func (r *ChatRepository) ReminderMode(ctx context.Context, user common.UserID) (subscription.ReminderMode, error) {
	var on, favorites bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
 SELECT np.enabled,COALESCE(u.favorite_reminders_only,false)
 FROM notification_preference np LEFT JOIN telegram_user u ON u.id=np.subject_id
 WHERE np.scope='user' AND np.subject_id=$1 AND np.kind=$2`, user.Value, common.NotifyPollReminders).Scan(&on, &favorites)
	if errors.Is(err, pgx.ErrNoRows) {
		return subscription.RemindersOff, nil
	}
	if err != nil || !on {
		return subscription.RemindersOff, err
	}
	if favorites {
		return subscription.RemindersFavorites, nil
	}
	return subscription.RemindersAll, nil
}

func (r *ChatRepository) SetReminderMode(ctx context.Context, user common.UserID, mode subscription.ReminderMode) error {
	if mode != subscription.RemindersOff && mode != subscription.RemindersAll && mode != subscription.RemindersFavorites {
		return fmt.Errorf("unknown reminder mode")
	}
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		if mode != subscription.RemindersOff {
			if err := r.ensureUser(ctx, user); err != nil {
				return err
			}
			_, err := executor(ctx, r.pool).Exec(ctx, "UPDATE telegram_user SET favorite_reminders_only=$2 WHERE id=$1", user.Value, mode == subscription.RemindersFavorites)
			if err != nil {
				return err
			}
		}
		return r.SetNotifyEnabled(ctx, common.ScopeUser, user.Value, string(common.NotifyPollReminders), mode != subscription.RemindersOff)
	})
}

// Apply the same preference before queueing and immediately before delivery.
func reminderTeamFilter(user, poll string) string {
	return ` AND NOT EXISTS (
 SELECT 1 FROM telegram_user u
 WHERE u.id=` + user + ` AND u.favorite_reminders_only AND NOT EXISTS (
 SELECT 1 FROM favorite_team f
 JOIN match_team mt ON mt.team_id=f.team_id
 JOIN match_poll candidate ON candidate.match_id=mt.match_id
 WHERE f.user_id=u.id AND candidate.id=` + poll + `))`
}
