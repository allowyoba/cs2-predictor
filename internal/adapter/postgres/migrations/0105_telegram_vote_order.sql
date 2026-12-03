-- +goose Up
CREATE TABLE telegram_vote_watermark (
    poll_id uuid NOT NULL REFERENCES match_poll(id) ON DELETE CASCADE,
    user_id bigint NOT NULL,
    update_id bigint NOT NULL,
    PRIMARY KEY (poll_id, user_id)
);

-- +goose Down
DROP TABLE telegram_vote_watermark;
