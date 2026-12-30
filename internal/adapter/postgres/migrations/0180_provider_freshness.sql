-- +goose Up
CREATE TABLE competition_provider_success (
    provider text PRIMARY KEY,
    observed_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE competition_provider_success;
