-- +goose Up
CREATE TABLE market_odds_search (LIKE match_odds_search INCLUDING ALL);
ALTER TABLE market_odds_search
    ADD FOREIGN KEY (match_id) REFERENCES esport_match(id) ON DELETE CASCADE,
    ADD FOREIGN KEY (first_team_id) REFERENCES team(id) ON DELETE CASCADE,
    ADD FOREIGN KEY (second_team_id) REFERENCES team(id) ON DELETE CASCADE;

CREATE TABLE poll_market_preview (
    poll_id uuid PRIMARY KEY REFERENCES match_poll(id) ON DELETE CASCADE,
    first_team_id uuid NOT NULL,
    second_team_id uuid NOT NULL,
    scheduled_at timestamptz NOT NULL,
    quote jsonb,
    allow_late boolean NOT NULL,
    notice_message_id bigint
);
CREATE INDEX poll_market_preview_pending ON poll_market_preview(poll_id)
    WHERE quote IS NULL AND allow_late;

-- +goose Down
DROP TABLE poll_market_preview;
DROP TABLE market_odds_search;
