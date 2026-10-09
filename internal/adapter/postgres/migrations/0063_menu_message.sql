-- +goose Up
CREATE TABLE chat_menu_message (
 chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 message_id bigint NOT NULL,
 locale text NOT NULL,
 created_at timestamptz NOT NULL,
 last_activity timestamptz NOT NULL,
 PRIMARY KEY (chat_id, message_id),
 CHECK (chat_id < 0)
);
CREATE INDEX chat_menu_message_activity_idx ON chat_menu_message(created_at);

-- +goose Down
DROP TABLE chat_menu_message;
