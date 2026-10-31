-- +goose Up
CREATE TABLE chat_odds_setting (
 chat_id bigint PRIMARY KEY REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 enabled boolean NOT NULL DEFAULT false
);
CREATE TABLE event_odds_mode (
 chat_id bigint REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 event_id uuid REFERENCES tournament_event(id) ON DELETE CASCADE,
 enabled boolean NOT NULL,
 PRIMARY KEY(chat_id,event_id)
);
ALTER TABLE match_poll ADD COLUMN odds_snapshot jsonb;
ALTER TABLE esport_match ADD COLUMN map_scores jsonb;
CREATE TABLE provider_http_cache (
 cache_key text PRIMARY KEY,
 response bytea NOT NULL,
 expires_at timestamptz NOT NULL
);
CREATE TABLE provider_request_budget (
 provider text NOT NULL,
 day date NOT NULL,
 attempts integer NOT NULL DEFAULT 0,
 PRIMARY KEY(provider,day)
);

CREATE TABLE ranking_roster_state (team_id uuid PRIMARY KEY REFERENCES team(id) ON DELETE CASCADE,published_at timestamptz NOT NULL);

-- +goose Down
DROP TABLE ranking_roster_state;
DROP TABLE provider_request_budget;
DROP TABLE provider_http_cache;
ALTER TABLE match_poll DROP COLUMN odds_snapshot;
ALTER TABLE esport_match DROP COLUMN map_scores;
DROP TABLE event_odds_mode;
DROP TABLE chat_odds_setting;
