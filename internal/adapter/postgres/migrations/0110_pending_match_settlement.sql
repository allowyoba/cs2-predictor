-- +goose Up
CREATE TABLE pending_match_settlement (
    match_id uuid PRIMARY KEY REFERENCES esport_match(id) ON DELETE CASCADE,
    retry_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX pending_match_settlement_retry_idx ON pending_match_settlement(retry_at, match_id);

-- +goose Down
DROP TABLE pending_match_settlement;
