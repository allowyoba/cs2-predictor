-- +goose Up
CREATE TABLE settings_survey_poll (
    poll_id text PRIMARY KEY,
    chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
    payload jsonb NOT NULL,
    completed_at timestamptz
);

-- +goose Down
DROP TABLE settings_survey_poll;
