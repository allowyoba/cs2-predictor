-- +goose Up
CREATE TABLE message_widget (
 id uuid PRIMARY KEY,
 source_chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 target_chat_id bigint NOT NULL,
 owner_id bigint NOT NULL DEFAULT 0,
 message_id bigint NOT NULL DEFAULT 0,
 expires_at timestamptz NOT NULL,
 view jsonb NOT NULL
);
CREATE INDEX message_widget_expiry_idx ON message_widget(expires_at);
-- +goose Down
DROP TABLE message_widget;
