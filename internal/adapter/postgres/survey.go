package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"cs2predictor/internal/platform/common"
)

func (o *Outbox) TrackSettingsSurvey(ctx context.Context, pollID string, chatID common.ChatID, payload []byte) error {
	_, err := executor(ctx, o.pool).Exec(ctx,
		"INSERT INTO settings_survey_poll(poll_id,chat_id,payload) VALUES($1,$2,$3::jsonb) ON CONFLICT DO NOTHING",
		pollID, chatID.Value, string(payload))
	return err
}

func (o *Outbox) CompleteSettingsSurvey(ctx context.Context, pollID string, counts []int) error {
	if len(counts) == 0 {
		return nil
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	return RunInTx(ctx, o.pool, func(txCtx context.Context) error {
		var payload string
		err := executor(txCtx, o.pool).QueryRow(txCtx,
			`UPDATE settings_survey_poll SET completed_at=now(),
                payload=payload || jsonb_build_object('counts',$2::jsonb)
			 WHERE poll_id=$1 AND completed_at IS NULL
			   AND jsonb_array_length(payload->'options')=jsonb_array_length($2::jsonb)
			 RETURNING (payload || jsonb_build_object('chatId',chat_id))::text`,
			pollID, string(encoded)).Scan(&payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = o.Enqueue(txCtx, "SURVEY", pollID, "telegram.settings-survey-result", payload)
		return err
	})
}
