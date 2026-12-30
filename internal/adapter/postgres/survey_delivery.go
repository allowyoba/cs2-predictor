package postgres

import (
	"context"
	"errors"

	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

const surveyInFlight = "(event_type IN ('telegram.settings-survey-result','telegram.setup-survey') AND payload ? 'surveyAttempt')"

// A saved job must still describe the original group and the verified result.
const surveySource = `CASE WHEN o.event_type='telegram.setup-survey' THEN
   o.aggregate_type='CHAT' AND o.aggregate_id=o.payload->>'chatId' AND o.payload->>'setupKey'<>'' AND NOT EXISTS (
    SELECT 1 FROM settings_survey_poll s WHERE to_jsonb(s.chat_id)=o.payload->'chatId'
     AND s.payload->>'setupKey'=o.payload->>'setupKey'
   )
 ELSE o.aggregate_type='SURVEY' AND EXISTS (
   SELECT 1 FROM settings_survey_poll s
   WHERE s.poll_id=o.aggregate_id AND to_jsonb(s.chat_id)=o.payload->'chatId'
    AND s.completed_at IS NOT NULL AND NOT s.payload ? 'resultSentAt'
    AND s.payload->'counts'=o.payload->'counts' AND s.payload->'options'=o.payload->'options'
    AND s.payload->'messageId' IS NOT DISTINCT FROM o.payload->'messageId'
    AND s.payload->'topic' IS NOT DISTINCT FROM o.payload->'topic'
    AND s.payload->'question' IS NOT DISTINCT FROM o.payload->'question'
    AND s.payload->'totalVoters' IS NOT DISTINCT FROM o.payload->'totalVoters'
    AND s.payload->'multiple' IS NOT DISTINCT FROM o.payload->'multiple'
 ) END`

// Claim only the exact pending row. A restart cannot turn a lost response into a new send.
func (o *Outbox) ClaimSurveyDelivery(ctx context.Context, event common.OutboxMessage) (string, error) {
	var token string
	err := executor(ctx, o.pool).QueryRow(ctx, `
 UPDATE outbox_event o SET payload=payload||jsonb_build_object('surveyAttempt',gen_random_uuid(),'surveyAttemptAt',now())
 WHERE id=$1 AND occurred_at=$2 AND aggregate_type=$3 AND aggregate_id=$4 AND event_type=$5 AND payload=$6::jsonb
 AND event_type IN ('telegram.settings-survey-result','telegram.setup-survey')
 AND `+surveySource+`
 AND NOT payload ? 'surveyAttempt' AND published_at IS NULL AND discarded_at IS NULL AND attempts<$7 AND next_attempt_at<=now()
 RETURNING payload->>'surveyAttempt'`, event.ID, event.OccurredAt, event.AggregateType, event.AggregateID, event.Type, event.Payload, common.OutboxMaxAttempts).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return token, err
}

func (o *Outbox) ReleaseSurveyDelivery(ctx context.Context, event common.OutboxMessage, token string) error {
	tag, err := executor(ctx, o.pool).Exec(ctx, `
 UPDATE outbox_event SET payload=payload-'surveyAttempt'-'surveyAttemptAt'
 WHERE id=$1 AND occurred_at=$2 AND payload->>'surveyAttempt'=$3 AND `+surveyInFlight+`
 AND published_at IS NULL AND discarded_at IS NULL`, event.ID, event.OccurredAt, token)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("survey attempt changed")
	}
	return err
}

const surveyReview = surveyInFlight + `
 AND published_at IS NULL AND discarded_at IS NULL AND attempts>=$1
 AND payload->'chatId'=to_jsonb($2::bigint) AND $2<0
 AND EXISTS (SELECT 1 FROM telegram_chat c WHERE c.id=$2 AND c.active)
 AND ` + surveySource

// The administrator needs the destination and expected content, never the requester's ID.
func (o *Outbox) SurveyDeliveries(ctx context.Context, id common.ChatID, token string, limit, offset int) ([]common.OutboxMessage, error) {
	if limit < 1 || limit > 50 || offset < 0 {
		return nil, errors.New("invalid delivery page")
	}
	rows, err := executor(ctx, o.pool).Query(ctx, `
 SELECT event_type, (payload-'requestedBy')::text
 FROM outbox_event o WHERE `+surveyReview+`
 AND ($3::text='' OR payload->>'surveyAttempt'=$3)
 ORDER BY occurred_at DESC,id LIMIT $4 OFFSET $5`, common.OutboxMaxAttempts, id.Value, token, limit, offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (common.OutboxMessage, error) {
		var e common.OutboxMessage
		err := row.Scan(&e.Type, &e.Payload)
		return e, err
	})
}

func (o *Outbox) RetrySurveyDelivery(ctx context.Context, id common.ChatID, token string) (bool, error) {
	tag, err := executor(ctx, o.pool).Exec(ctx, `
 UPDATE outbox_event o SET attempts=0,next_attempt_at=now(),last_error=NULL,
 payload=payload-'surveyAttempt'-'surveyAttemptAt'
 WHERE `+surveyReview+` AND payload->>'surveyAttempt'=$3 AND (payload->>'surveyAttemptAt')::timestamptz<=now()-interval '5 minutes'`,
		common.OutboxMaxAttempts, id.Value, token)
	return tag.RowsAffected() == 1, err
}

// A reply to the bot's original message resolves only the matching outstanding attempt.
func (o *Outbox) ConfirmSurveyDelivery(ctx context.Context, id common.ChatID, token string, messageID int64, pollID string, closeDate int64) (bool, error) {
	if messageID <= 0 {
		return false, nil
	}
	confirmed := false
	err := RunInTx(ctx, o.pool, func(tx context.Context) error {
		var kind, aggregate, payload string
		err := executor(tx, o.pool).QueryRow(tx, `
   UPDATE outbox_event o SET published_at=now(),last_error=NULL,
   payload=payload-'surveyAttempt'-'surveyAttemptAt'
   WHERE `+surveyReview+` AND payload->>'surveyAttempt'=$3
   AND (event_type='telegram.setup-survey')=($4::text<>'')
   AND NOT EXISTS (SELECT 1 FROM settings_survey_poll s WHERE s.chat_id=$2
     AND ($5::bigint)::text IN (s.payload->>'messageId',s.payload->>'resultMessageId'))
   RETURNING event_type,aggregate_id,((payload-'requestedBy'-'locale'-'inTopic')||
    jsonb_build_object('messageId',$5::bigint,'closeDate',$6::bigint))::text`,
			common.OutboxMaxAttempts, id.Value, token, pollID, messageID, closeDate).Scan(&kind, &aggregate, &payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if kind == "telegram.setup-survey" {
			if err = o.TrackSettingsSurvey(tx, pollID, id, []byte(payload)); err != nil {
				return err
			}
			var matched bool
			err = executor(tx, o.pool).QueryRow(tx, `SELECT EXISTS(SELECT 1 FROM settings_survey_poll
    WHERE poll_id=$1 AND chat_id=$2 AND payload=$3::jsonb)`, pollID, id.Value, payload).Scan(&matched)
			if err != nil {
				return err
			}
			if !matched {
				return errors.New("survey receipt conflict")
			}
		} else {
			tag, err := executor(tx, o.pool).Exec(tx, `UPDATE settings_survey_poll
    SET payload=payload||jsonb_build_object('resultSentAt',now(),'resultMessageId',$3::bigint,'resultSource','telegram_reply')
    WHERE poll_id=$1 AND chat_id=$2 AND completed_at IS NOT NULL AND NOT payload ? 'resultSentAt'`, aggregate, id.Value, messageID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("summary receipt conflict")
			}
		}
		confirmed = true
		return nil
	})
	return confirmed && err == nil, err
}
