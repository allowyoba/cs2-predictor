-- +goose Up
ALTER TABLE ai_prediction_attempt
 ADD COLUMN status text NOT NULL DEFAULT 'REQUESTED' CHECK(status IN ('REQUESTED','SAVED','FAILED','STALE','INTERRUPTED')),
 ADD COLUMN finished_at timestamptz,
 ADD COLUMN error_code text;
UPDATE ai_prediction_attempt a SET status=CASE WHEN f.match_id IS NULL THEN 'INTERRUPTED' ELSE 'SAVED' END,
 finished_at=COALESCE(f.predicted_at,a.attempted_at)
 FROM esport_match m LEFT JOIN ai_prediction f ON f.match_id=m.id WHERE a.match_id=m.id;
ALTER TABLE ai_prediction
 ADD COLUMN confidence smallint CHECK(confidence BETWEEN 0 AND 100),
 ADD COLUMN reason text NOT NULL DEFAULT '',
 ADD COLUMN reason_en text NOT NULL DEFAULT '';
CREATE TABLE ai_prediction_evidence (
 match_id uuid NOT NULL REFERENCES ai_prediction(match_id) ON DELETE CASCADE,
 kind text NOT NULL CHECK(kind IN ('FACT','MISSING')),
 position integer NOT NULL CHECK(position>0),
 value text NOT NULL,
 PRIMARY KEY(match_id,kind,position)
);
UPDATE ai_prediction SET confidence=(answer->>'confidence')::smallint,
 reason=COALESCE(answer->>'reason',''),reason_en=COALESCE(answer->>'reason_en','');
INSERT INTO ai_prediction_evidence(match_id,kind,position,value)
 SELECT f.match_id,'FACT',x.position,x.value FROM ai_prediction f CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(f.answer->'facts','[]')) WITH ORDINALITY x(value,position)
 UNION ALL
 SELECT f.match_id,'MISSING',x.position,x.value FROM ai_prediction f CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(f.answer->'missing','[]')) WITH ORDINALITY x(value,position);
ALTER TABLE ai_prediction DROP COLUMN answer;
ALTER TABLE ai_prediction ADD CONSTRAINT ai_prediction_distinct_teams CHECK(first_team_id<>second_team_id);
ALTER TABLE rendered_card ADD COLUMN last_used_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX rendered_card_last_used ON rendered_card(last_used_at);
CREATE TABLE telegram_media_file (
 cache_key text NOT NULL,
 bot_id bigint NOT NULL,
 kind text NOT NULL CHECK(kind IN ('photo','animation')),
 file_id text NOT NULL CHECK(length(file_id)>0),
 last_used_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(cache_key,bot_id,kind)
);
CREATE INDEX telegram_media_file_last_used ON telegram_media_file(last_used_at);
CREATE TABLE ranking_channel_state (
 published_at timestamptz,
 source text NOT NULL,
 channel text NOT NULL,
 last_success_at timestamptz,
 last_error_at timestamptz,
 last_error text NOT NULL DEFAULT '',
 consecutive_failures integer NOT NULL DEFAULT 0 CHECK(consecutive_failures>=0),
 PRIMARY KEY(source,channel)
);
CREATE TABLE ranking_source_channel (
 source text PRIMARY KEY,
 channel text NOT NULL,
 FOREIGN KEY(source,channel) REFERENCES ranking_channel_state(source,channel)
);
ALTER TABLE poll_message_delivery DROP CONSTRAINT poll_message_delivery_kind_check;
ALTER TABLE poll_message_delivery ADD CONSTRAINT poll_message_delivery_kind_check CHECK(kind IN ('AI_FORECAST','GIF_CARD','STREAM_LINK','PIN','UNPIN'));
CREATE TABLE telegram_delivery_receipt (
 delivery_key text PRIMARY KEY,
 response jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE telegram_delivery_receipt;
DELETE FROM poll_message_delivery WHERE kind IN ('PIN','UNPIN');
ALTER TABLE poll_message_delivery DROP CONSTRAINT poll_message_delivery_kind_check;
ALTER TABLE poll_message_delivery ADD CONSTRAINT poll_message_delivery_kind_check CHECK(kind IN ('AI_FORECAST','GIF_CARD','STREAM_LINK'));
DROP TABLE ranking_source_channel;
DROP TABLE ranking_channel_state;
DROP TABLE telegram_media_file;
DROP INDEX rendered_card_last_used;
ALTER TABLE rendered_card DROP COLUMN last_used_at;
ALTER TABLE ai_prediction DROP CONSTRAINT ai_prediction_distinct_teams;
ALTER TABLE ai_prediction ADD COLUMN answer jsonb;
UPDATE ai_prediction SET answer=jsonb_build_object('first',first_score,'second',second_score,'confidence',confidence,'reason',reason,'reason_en',reason_en,'facts',COALESCE((SELECT jsonb_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=ai_prediction.match_id AND e.kind='FACT'),'[]'),'missing',COALESCE((SELECT jsonb_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=ai_prediction.match_id AND e.kind='MISSING'),'[]'));
ALTER TABLE ai_prediction ALTER COLUMN answer SET NOT NULL;
DROP TABLE ai_prediction_evidence;
ALTER TABLE ai_prediction DROP COLUMN confidence,DROP COLUMN reason,DROP COLUMN reason_en;
ALTER TABLE ai_prediction_attempt DROP COLUMN status,DROP COLUMN finished_at,DROP COLUMN error_code;
