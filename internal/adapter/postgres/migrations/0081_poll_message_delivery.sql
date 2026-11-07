-- +goose Up
CREATE TABLE poll_message_delivery (
 poll_id uuid NOT NULL REFERENCES match_poll(id) ON DELETE CASCADE,
 kind text NOT NULL CHECK(kind IN ('AI_FORECAST','GIF_CARD','STREAM_LINK')),
 queued_at timestamptz NOT NULL DEFAULT now(),
 message_id bigint,
 PRIMARY KEY(poll_id,kind)
);
-- +goose Down
DROP TABLE poll_message_delivery;
