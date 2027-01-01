-- +goose Up
CREATE TABLE telegram_menu_sync (
    bot_id bigint NOT NULL CHECK (bot_id > 0),
    slot text NOT NULL,
    digest text NOT NULL CHECK (length(digest) = 64 OR (slot = 'cooldown' AND digest = '')),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (bot_id, slot)
);

-- +goose Down
DROP TABLE telegram_menu_sync;
