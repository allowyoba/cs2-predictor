-- +goose Up
ALTER TABLE moderator_invitation ADD COLUMN request_id uuid UNIQUE;

-- +goose Down
ALTER TABLE moderator_invitation DROP COLUMN request_id;
