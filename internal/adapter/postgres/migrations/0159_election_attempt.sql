-- +goose Up
ALTER TABLE annual_election ADD COLUMN send_attempt uuid;

-- +goose Down
ALTER TABLE annual_election DROP COLUMN send_attempt;
