package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/platform/common"
)

const menuSetupLock = "cs2predictor:menu-setup"

type menuOwnerKey struct{}

func (r *TelegramMedia) WithMenuState(ctx context.Context, bot int64, fn func(context.Context, map[string]string) error) error {
	held, err := NewClusterLock(r.pool).Execute(ctx, menuSetupLock, func(ctx context.Context) error {
		rows, err := r.pool.Query(ctx, "SELECT slot,digest,expires_at FROM telegram_menu_sync WHERE bot_id=$1 AND expires_at>now()", bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		known := map[string]string{}
		for rows.Next() {
			var slot, digest string
			var until time.Time
			if err := rows.Scan(&slot, &digest, &until); err != nil {
				return err
			}
			if slot == "cooldown" {
				return common.Deferred(until, "menu cooldown")
			}
			known[slot] = digest
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return fn(ctx, known)
	})
	if err == nil && !held {
		return errors.New("menu setup busy")
	}
	return err
}

func (r *TelegramMedia) RecordMenu(ctx context.Context, bot int64, slot, digest string, until time.Time) error {
	owner, _ := ctx.Value(menuOwnerKey{}).(*lockOwner)
	if owner == nil {
		return errLockSession
	}
	if digest == "" && slot != "cooldown" {
		return owner.write(ctx, "DELETE FROM telegram_menu_sync WHERE bot_id=$1 AND slot=$2", bot, slot)
	}
	return owner.write(ctx, `INSERT INTO telegram_menu_sync(bot_id,slot,digest,expires_at) VALUES($1,$2,$3,$4)
 ON CONFLICT(bot_id,slot) DO UPDATE SET digest=excluded.digest,expires_at=excluded.expires_at`, bot, slot, digest, until)
}
