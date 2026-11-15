-- +goose Up
ALTER TABLE event_chat_completion ADD COLUMN recap jsonb;

CREATE TABLE event_recap_replay (
    event_id uuid NOT NULL,
    chat_id bigint NOT NULL,
    operation text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (event_id, chat_id, operation),
    FOREIGN KEY (chat_id, event_id) REFERENCES event_chat_completion(chat_id, event_id)
        ON UPDATE CASCADE ON DELETE CASCADE
);

-- +goose Down
DROP TABLE event_recap_replay;
ALTER TABLE event_chat_completion DROP COLUMN recap;
