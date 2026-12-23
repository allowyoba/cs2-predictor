-- +goose Up
ALTER TABLE annual_election ADD COLUMN closure_check_at timestamptz;

-- +goose Down
ALTER TABLE annual_election DROP COLUMN closure_check_at;
