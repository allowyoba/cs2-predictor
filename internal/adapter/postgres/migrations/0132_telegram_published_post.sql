-- +goose Up
CREATE TABLE telegram_published_post (
    chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
    topic_id bigint NOT NULL DEFAULT 0,
    post_key text NOT NULL CHECK (post_key <> ''),
    message_id bigint NOT NULL CHECK (message_id > 0),
    media text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (chat_id, topic_id, post_key)
);

-- +goose Down
DROP TABLE telegram_published_post;
