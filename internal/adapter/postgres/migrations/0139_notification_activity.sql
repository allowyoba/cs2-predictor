-- +goose Up
CREATE TABLE personal_notification_activity (
    day date PRIMARY KEY,
    enabled bigint NOT NULL DEFAULT 0,
    disabled bigint NOT NULL DEFAULT 0
);

-- +goose StatementBegin
CREATE FUNCTION count_personal_notification_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.enabled IS DISTINCT FROM COALESCE(OLD.enabled, false) THEN
        INSERT INTO personal_notification_activity(day, enabled, disabled)
        VALUES ((now() AT TIME ZONE 'UTC')::date, NEW.enabled::integer, (NOT NEW.enabled)::integer)
        ON CONFLICT (day) DO UPDATE SET
          enabled = personal_notification_activity.enabled + EXCLUDED.enabled,
          disabled = personal_notification_activity.disabled + EXCLUDED.disabled;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER count_personal_notification_change
AFTER INSERT OR UPDATE OF enabled ON notification_preference
FOR EACH ROW WHEN (NEW.scope='user' AND NEW.kind IN ('recaps','event_recaps','reminders'))
EXECUTE FUNCTION count_personal_notification_change();

-- +goose Down
DROP TRIGGER count_personal_notification_change ON notification_preference;
DROP FUNCTION count_personal_notification_change();
DROP TABLE personal_notification_activity;
