package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/platform/common"
)

func (o *Outbox) TrackSettingsSurvey(ctx context.Context, pollID string, chatID common.ChatID, payload []byte) error {
	// A native timer can close the poll without a final webhook.
	_, err := executor(ctx, o.pool).Exec(ctx, `
 WITH tracked AS (
   INSERT INTO settings_survey_poll(poll_id,chat_id,payload) VALUES($1,$2,$3::jsonb)
   ON CONFLICT DO NOTHING RETURNING poll_id,chat_id,payload
 )
 INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,next_attempt_at)
 SELECT gen_random_uuid(),'SURVEY',poll_id,'telegram.settings-survey-check',
   jsonb_build_object('chatId',chat_id,'messageId',payload->'messageId','topic',payload->'topic'),
   now(),to_timestamp((payload->>'closeDate')::bigint)+interval '2 minutes'
 FROM tracked WHERE chat_id<0 AND payload->'chatId'=to_jsonb(chat_id)
   AND jsonb_typeof(payload->'multiple')='boolean' AND length(payload->>'question')>0
   AND jsonb_typeof(payload->'messageId')='number' AND payload->>'messageId' ~ '^[1-9][0-9]{0,15}$'
   AND jsonb_typeof(payload->'closeDate')='number' AND payload->>'closeDate' ~ '^[1-9][0-9]{9}$'`,
		pollID, chatID.Value, string(payload))
	return err
}

const dueSurveyCheck = `poll_id=$1 AND chat_id=$2 AND completed_at IS NULL
   AND payload->'chatId'=to_jsonb($2::bigint) AND payload->'messageId'=to_jsonb($3::bigint)
   AND payload->>'topic' IS NOT DISTINCT FROM ($4::bigint)::text
   AND payload->'closeDate' BETWEEN to_jsonb(extract(epoch FROM now()-interval '1 day'))
                               AND to_jsonb(extract(epoch FROM now()-interval '2 minutes'))
   AND NOT payload ? 'recheckIssue'
   AND EXISTS(SELECT 1 FROM telegram_chat c WHERE c.id=s.chat_id AND c.active)`

func (o *Outbox) BeginSurveyCheck(ctx context.Context, pollID string, id common.ChatID, messageID int64, topic *int64) (common.SurveyCheck, error) {
	check := common.SurveyCheck{PollID: pollID, ChatID: id, MessageID: messageID, Topic: topic}
	err := executor(ctx, o.pool).QueryRow(ctx, `
 UPDATE settings_survey_poll s SET payload=payload||jsonb_build_object('recheckAt',now())
 WHERE `+dueSurveyCheck+`
 RETURNING (payload->>'closeDate')::bigint,payload->>'question',(payload->>'recheckAt')::timestamptz`,
		pollID, id.Value, messageID, topic).Scan(&check.CloseDate, &check.Question, &check.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return common.SurveyCheck{}, nil
	}
	return check, err
}

// A webhook, newer attempt or group migration may have won during the edit.
func (o *Outbox) RecordSurveyCheckIssue(ctx context.Context, check common.SurveyCheck, issue common.SurveyCheckIssue) error {
	if !issue.Valid() || check.StartedAt.IsZero() {
		return errors.New("invalid survey check status")
	}
	_, err := executor(ctx, o.pool).Exec(ctx, `
 UPDATE settings_survey_poll s SET payload=payload||jsonb_build_object('recheckIssue',$6::text)
 WHERE `+dueSurveyCheck+` AND (payload->>'recheckAt')::timestamptz=$5`,
		check.PollID, check.ChatID.Value, check.MessageID, check.Topic, check.StartedAt, string(issue))
	return err
}

// Only the first open update matters. Hidden tallies never enter storage.
func (o *Outbox) RecordOpenSurvey(ctx context.Context, pollID string) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `
 UPDATE settings_survey_poll SET payload=payload || jsonb_build_object('openUpdateAt',now())
 WHERE poll_id=$1 AND completed_at IS NULL AND NOT (payload ? 'openUpdateAt')`, pollID)
	return err
}

// Only record the failure category for known open surveys, never partial totals.
func (o *Outbox) RecordIncompleteSurvey(ctx context.Context, pollID string) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `
 UPDATE settings_survey_poll SET payload=payload || jsonb_build_object('closureIssue','totals','rejectedAt',now())
 WHERE poll_id=$1 AND completed_at IS NULL AND NOT (payload ? 'closureIssue')`, pollID)
	return err
}

func surveyCountsSource(result common.SurveyClosure) string {
	switch {
	case result.ChatID.Value == 0 && result.MessageID == 0 && !result.FromCheck:
		return "telegram_update"
	case result.ChatID.Value == 0 || result.MessageID <= 0:
		return ""
	case !result.FromCheck:
		return "telegram_reply"
	case result.TotalVoters == nil || *result.TotalVoters <= 0:
		return ""
	default:
		return "telegram_edit"
	}
}

func (o *Outbox) CompleteSettingsSurvey(ctx context.Context, result common.SurveyClosure) (bool, error) {
	source := surveyCountsSource(result)
	if source == "" || len(result.Counts) == 0 || len(result.Counts) != len(result.Options) {
		return false, nil
	}
	for _, v := range result.Counts {
		if v < 0 {
			return false, nil
		}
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
		var valid bool
		err := executor(txCtx, o.pool).QueryRow(txCtx, `
 WITH checked AS (
  SELECT poll_id, CASE
    WHEN payload->'options' IS DISTINCT FROM $4::jsonb THEN 'options'
    WHEN payload ? 'multiple' AND payload->'multiple' IS DISTINCT FROM to_jsonb($8::boolean) THEN 'mode'
  END AS issue
  FROM settings_survey_poll WHERE poll_id=$1 AND completed_at IS NULL
    AND ($3::text <> 'telegram_edit' OR payload ? 'recheckAt')
    AND ($5::bigint=0 OR (chat_id=$5 AND payload->'messageId'=to_jsonb($6::bigint)))
  FOR UPDATE
 )
 UPDATE settings_survey_poll s SET
 completed_at=CASE WHEN checked.issue IS NULL THEN now() END,
 payload=s.payload || CASE WHEN checked.issue IS NULL THEN
    jsonb_build_object('counts',$2::jsonb,'countsSource',$3::text,'reconciledAt',now())
    || CASE WHEN $7::integer IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('totalVoters',$7::integer,'multiple',$8::boolean) END
  ELSE jsonb_build_object('closureIssue',checked.issue,'rejectedAt',now()) END
 FROM checked WHERE s.poll_id=checked.poll_id AND ($5=0 OR checked.issue IS NULL)
 RETURNING completed_at IS NOT NULL, (CASE WHEN s.payload->'chatId'=to_jsonb(s.chat_id)
     THEN s.payload ELSE s.payload-'recheckAt' END || jsonb_build_object('chatId',s.chat_id))::text`,
			result.PollID, string(encoded), source, string(options), result.ChatID.Value, result.MessageID, result.TotalVoters, result.Multiple).Scan(&valid, &payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || !valid {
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

func (o *Outbox) MarkSurveyResultSent(ctx context.Context, pollID string, messageID int64) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `UPDATE settings_survey_poll SET payload=payload
 || jsonb_build_object('resultSentAt',now())
 || CASE WHEN $2::bigint>0 THEN jsonb_build_object('resultMessageId',$2::bigint) ELSE '{}'::jsonb END
 WHERE poll_id=$1 AND completed_at IS NOT NULL AND NOT (payload ? 'resultSentAt')`, pollID, messageID)
	return err
}

// Serialize confirmations for the group, including two admins using different previews.
func (o *Outbox) surveyInProgress(ctx context.Context, id common.ChatID, raw string) (bool, error) {
	ex := executor(ctx, o.pool)
	var active bool
	err := ex.QueryRow(ctx, `SELECT active FROM telegram_chat WHERE id=$1 FOR NO KEY UPDATE`, id.Value).Scan(&active)
	if err != nil || !active {
		return true, err
	}
	var busy bool
	err = ex.QueryRow(ctx, `
 WITH requests AS (
    SELECT payload FROM outbox_event
     WHERE event_type='telegram.setup-survey' AND aggregate_id=$1::bigint::text
       AND published_at IS NULL AND discarded_at IS NULL
    UNION ALL
    SELECT payload FROM settings_survey_poll
     WHERE chat_id=$1 AND completed_at IS NULL AND payload->'closeDate'>to_jsonb(extract(epoch FROM now()))
 )
 SELECT EXISTS (SELECT 1 FROM requests
  WHERE payload->>'topic' IS NOT DISTINCT FROM $2::jsonb->>'topic'
    AND (coalesce(payload->>'questionKey',payload->>'setupKey')=coalesce($2::jsonb->>'questionKey',$2::jsonb->>'setupKey')
      OR (payload->>'question'=$2::jsonb->>'question' AND payload->'options'=$2::jsonb->'options')))`, id.Value, raw).Scan(&busy)
	return busy, err
}

func (o *Outbox) QueueSetupSurvey(ctx context.Context, chatID common.ChatID, key, payload string) (bool, error) {
	var added bool
	err := RunInTx(ctx, o.pool, func(tx context.Context) error {
		if busy, err := o.surveyInProgress(tx, chatID, payload); err != nil || busy {
			return err
		}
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

func (o *Outbox) SurveyReports(ctx context.Context, id common.ChatID, limit, offset int) ([]common.SurveyReport, error) {
	if limit < 1 || limit > 20 || offset < 0 {
		return nil, errors.New("invalid survey page")
	}
	rows, err := executor(ctx, o.pool).Query(ctx, `
 SELECT COALESCE(payload->>'question',''),payload->'options',
   CASE WHEN completed_at IS NOT NULL THEN payload->'counts' END,
   CASE WHEN completed_at IS NOT NULL THEN (payload->>'totalVoters')::integer END,
   COALESCE((payload->>'messageId')::bigint,0),
   COALESCE((payload->>'resultMessageId')::bigint,0),
   (payload->>'topic')::bigint,COALESCE((payload->>'closeDate')::bigint,0),
   completed_at IS NOT NULL,payload ? 'resultSentAt',payload ? 'openUpdateAt',
   CASE WHEN completed_at IS NULL THEN COALESCE(payload->>'closureIssue','') ELSE '' END,
   CASE WHEN completed_at IS NULL THEN COALESCE(payload->>'recheckIssue','') ELSE '' END,
   completed_at IS NOT NULL AND COALESCE(payload->>'countsSource','') NOT IN ('telegram_reply','telegram_update','telegram_edit')
 FROM settings_survey_poll WHERE chat_id=$1
 ORDER BY (completed_at IS NULL) DESC, (payload->>'closeDate')::bigint DESC NULLS LAST,
          completed_at DESC, poll_id DESC
 LIMIT $2 OFFSET $3`, id.Value, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (common.SurveyReport, error) {
		var v common.SurveyReport
		err := row.Scan(&v.Question, &v.Options, &v.Counts, &v.TotalVoters, &v.MessageID, &v.ResultMessageID,
			&v.Topic, &v.CloseDate, &v.Completed, &v.Delivered, &v.OpenUpdateSeen, &v.ClosureIssue, &v.RecheckIssue, &v.Archived)
		return v, err
	})
}
