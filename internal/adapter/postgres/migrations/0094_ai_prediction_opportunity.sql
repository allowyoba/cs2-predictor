-- +goose Up
CREATE TABLE ai_prediction_opportunity (
    match_id uuid PRIMARY KEY REFERENCES esport_match(id) ON DELETE CASCADE,
    first_eligible_at timestamptz NOT NULL,
    first_selected_at timestamptz,
    last_quota_denied_at timestamptz
);

-- +goose Down
DROP TABLE ai_prediction_opportunity;
