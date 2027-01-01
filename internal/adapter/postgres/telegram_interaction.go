package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TelegramInteraction stores the time a user's bucket will next be full.
// A denial leaves that deadline unchanged.
type TelegramInteraction struct {
	Pool  *pgxpool.Pool
	Step  time.Duration
	Burst int
}

func (l TelegramInteraction) Admit(ctx context.Context, botID, actorID int64) (bool, error) {
	if l.Step < time.Microsecond || l.Burst < 1 || botID <= 0 || actorID <= 0 {
		return false, errors.New("invalid interaction limit or identity")
	}
	var allowed bool
	err := l.Pool.QueryRow(ctx, `
 WITH admitted AS (
 INSERT INTO telegram_interaction AS b(bot_id,actor_id,full_at)
 VALUES ($1,$2,statement_timestamp()+$3::interval)
 ON CONFLICT(bot_id,actor_id) DO UPDATE
 SET full_at=greatest(b.full_at,statement_timestamp())+$3::interval
 WHERE b.full_at<=statement_timestamp()+$3::interval*($4::integer-1)
 RETURNING 1
 ), expired AS (
  DELETE FROM telegram_interaction WHERE (bot_id,actor_id) IN (
    SELECT bot_id,actor_id FROM telegram_interaction
    WHERE EXISTS(SELECT FROM admitted)
      AND full_at<statement_timestamp()-interval '10 minutes' AND (bot_id,actor_id)<>($1,$2)
    ORDER BY full_at LIMIT 8 FOR UPDATE SKIP LOCKED
  )
 )
 SELECT EXISTS(SELECT FROM admitted)`, botID, actorID, l.Step, l.Burst).Scan(&allowed)
	return allowed, err
}
