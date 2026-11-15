-- +goose Up
CREATE TABLE match_market_quote_history (
    match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
    observed_at timestamptz NOT NULL,
    bookmaker text NOT NULL,
    first_team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
    second_team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
    series_kind text NOT NULL,
    series_size integer NOT NULL,
    prices jsonb NOT NULL,
    PRIMARY KEY (match_id, observed_at, bookmaker, first_team_id, second_team_id, series_kind, series_size)
);

-- +goose Down
DROP TABLE match_market_quote_history;
