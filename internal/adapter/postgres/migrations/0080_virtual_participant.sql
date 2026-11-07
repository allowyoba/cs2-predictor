-- +goose Up
CREATE TABLE ai_prediction_attempt (
 match_id uuid PRIMARY KEY REFERENCES esport_match(id) ON DELETE CASCADE,
 attempts integer NOT NULL DEFAULT 1,
 attempted_at timestamptz NOT NULL
);
CREATE TABLE ai_prediction (
 match_id uuid PRIMARY KEY REFERENCES esport_match(id) ON DELETE CASCADE,
 profile text NOT NULL,
 model text NOT NULL,
 first_team_id uuid NOT NULL REFERENCES team(id),
 second_team_id uuid NOT NULL REFERENCES team(id),
 first_score integer NOT NULL CHECK(first_score>=0),
 second_score integer NOT NULL CHECK(second_score>=0),
 series_kind text NOT NULL,
 series_size integer NOT NULL CHECK(series_size>0),
 context jsonb NOT NULL,
 answer jsonb NOT NULL,
 requested_at timestamptz NOT NULL,
 predicted_at timestamptz NOT NULL
);
CREATE TABLE ai_poll_entry (
 poll_id uuid PRIMARY KEY REFERENCES match_poll(id) ON DELETE CASCADE,
 match_id uuid NOT NULL REFERENCES ai_prediction(match_id) ON DELETE CASCADE,
 enrolled_at timestamptz NOT NULL
);
-- +goose Down
DROP TABLE ai_poll_entry;
DROP TABLE ai_prediction;
DROP TABLE ai_prediction_attempt;
