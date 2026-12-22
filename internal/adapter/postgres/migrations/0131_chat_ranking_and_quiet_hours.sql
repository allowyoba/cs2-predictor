-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN exact_tiebreak boolean NOT NULL DEFAULT false,
    ADD COLUMN quiet_silent boolean NOT NULL DEFAULT false;
ALTER TABLE event_chat_completion ADD COLUMN exact_tiebreak boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE event_chat_completion DROP COLUMN exact_tiebreak;
ALTER TABLE telegram_chat DROP COLUMN exact_tiebreak, DROP COLUMN quiet_silent;
