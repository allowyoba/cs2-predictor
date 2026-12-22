package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"cs2predictor/internal/platform/common"
)

func (o *Outbox) TrackSettingsSurvey(ctx context.Context, pollID string, chatID common.ChatID, payload []byte) error {
	_, err := executor(ctx, o.pool).Exec(ctx,
		"INSERT INTO settings_survey_poll(poll_id,chat_id,payload) VALUES($1,$2,$3::jsonb) ON CONFLICT DO NOTHING",
		pollID, chatID.Value, string(payload))
	return err
}

func (o *Outbox) CompleteSettingsSurvey(ctx context.Context, result common.SurveyClosure) (bool, error) {
	if len(result.Counts) == 0 || len(result.Counts) != len(result.Options) {
		return false, nil
	}
	for _, v := range result.Counts {
		if v < 0 {
			return false, nil
		}
	}
	source := "telegram_update"
	if result.ChatID.Value != 0 || result.MessageID != 0 {
		if result.ChatID.Value == 0 || result.MessageID <= 0 {
			return false, nil
		}
		source = "telegram_reply"
	}
	options, err := json.Marshal(result.Options)
	if err != nil {
		return false, err
	}
	encoded, err := json.Marshal(result.Counts)
	if err != nil {
		return false, err
	}
	changed := false
	err = RunInTx(ctx, o.pool, func(txCtx context.Context) error {
		var payload string
		err := executor(txCtx, o.pool).QueryRow(txCtx, `
 UPDATE settings_survey_poll SET completed_at=now(),
 payload=payload || jsonb_build_object('counts',$2::jsonb,'countsSource',$3::text,'reconciledAt',now())
  || CASE WHEN $7::integer IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('totalVoters',$7::integer,'multiple',$8::boolean) END
 WHERE poll_id=$1 AND completed_at IS NULL AND payload->'options'=$4::jsonb
 AND ($5::bigint=0 OR (chat_id=$5 AND payload->'messageId'=to_jsonb($6::bigint)))
 RETURNING (payload || jsonb_build_object('chatId',chat_id))::text`,
			result.PollID, string(encoded), source, string(options), result.ChatID.Value, result.MessageID, result.TotalVoters, result.Multiple).Scan(&payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = o.Enqueue(txCtx, "SURVEY", result.PollID, "telegram.settings-survey-result", payload)
		changed = err == nil
		return err
	})
	return changed && err == nil, err
}

func (o *Outbox) SurveyResultSent(ctx context.Context, pollID string) (bool, error) {
	var sent bool
	err := executor(ctx, o.pool).QueryRow(ctx, `SELECT payload ? 'resultSentAt' FROM settings_survey_poll WHERE poll_id=$1`, pollID).Scan(&sent)
	return sent, err
}

func (o *Outbox) MarkSurveyResultSent(ctx context.Context, pollID string) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `UPDATE settings_survey_poll SET payload=payload || jsonb_build_object('resultSentAt',now()) WHERE poll_id=$1 AND NOT (payload ? 'resultSentAt')`, pollID)
	return err
}

func (o *Outbox) QueueSetupSurvey(ctx context.Context, chatID common.ChatID, key, payload string) (bool, error) {
	var added bool
	err := RunInTx(ctx, o.pool, func(tx context.Context) error {
		claimed, err := NewScheduledReportRepository(o.pool).Claim(tx, chatID, "INITIAL_SURVEY", key)
		if err != nil || !claimed {
			return err
		}
		_, err = o.Enqueue(tx, "CHAT", strconv.FormatInt(chatID.Value, 10), "telegram.setup-survey", payload)
		added = err == nil
		return err
	})
	return added, err
}

func (o *Outbox) SetupSurveySent(ctx context.Context, id common.ChatID, key string) (bool, error) {
	var sent bool
	err := executor(ctx, o.pool).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM settings_survey_poll WHERE chat_id=$1 AND payload->>'setupKey'=$2)`, id.Value, key).Scan(&sent)
	return sent, err
}
