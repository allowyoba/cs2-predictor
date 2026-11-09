-- +goose Up
-- Older images insert the immutable JSON response; normalize both writer versions.
-- +goose StatementBegin
CREATE FUNCTION normalize_ai_response() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 NEW.confidence=(NEW.answer->>'confidence')::smallint;
 NEW.reason=COALESCE(NEW.answer->>'reason','');
 NEW.reason_en=COALESCE(NEW.answer->>'reason_en','');
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER normalize_ai_response_before_insert BEFORE INSERT ON ai_prediction FOR EACH ROW EXECUTE FUNCTION normalize_ai_response();
-- +goose StatementBegin
CREATE FUNCTION normalize_ai_evidence() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO ai_prediction_evidence(match_id,kind,position,value)
 SELECT NEW.match_id,'FACT',x.position,x.value FROM jsonb_array_elements_text(COALESCE(NULLIF(NEW.answer->'facts','null'),'[]')) WITH ORDINALITY x(value,position)
 UNION ALL SELECT NEW.match_id,'MISSING',x.position,x.value FROM jsonb_array_elements_text(COALESCE(NULLIF(NEW.answer->'missing','null'),'[]')) WITH ORDINALITY x(value,position);
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER normalize_ai_evidence_after_insert AFTER INSERT ON ai_prediction FOR EACH ROW EXECUTE FUNCTION normalize_ai_evidence();
-- +goose Down
DROP TRIGGER normalize_ai_evidence_after_insert ON ai_prediction;
DROP FUNCTION normalize_ai_evidence();
DROP TRIGGER normalize_ai_response_before_insert ON ai_prediction;
DROP FUNCTION normalize_ai_response();
