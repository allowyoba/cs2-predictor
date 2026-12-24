-- +goose Up
ALTER TABLE poll_message_delivery DROP CONSTRAINT poll_message_delivery_kind_check;
ALTER TABLE poll_message_delivery ADD CONSTRAINT poll_message_delivery_kind_check
    CHECK (kind IN ('AI_FORECAST','GIF_CARD','STREAM_LINK','PIN','UNPIN','SCHEDULE'));

-- +goose Down
DELETE FROM poll_message_delivery WHERE kind='SCHEDULE';
ALTER TABLE poll_message_delivery DROP CONSTRAINT poll_message_delivery_kind_check;
ALTER TABLE poll_message_delivery ADD CONSTRAINT poll_message_delivery_kind_check
    CHECK (kind IN ('AI_FORECAST','GIF_CARD','STREAM_LINK','PIN','UNPIN'));
