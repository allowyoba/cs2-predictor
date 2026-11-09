-- +goose Up
ALTER TABLE poll_odds_snapshot ADD COLUMN observed_at timestamptz;
ALTER TABLE chat_odds_setting
 ADD COLUMN publication_mode text NOT NULL DEFAULT 'INFO' CHECK(publication_mode IN ('INFO','WAIT','LATE','SEPARATE')),
 ADD COLUMN rankings text NOT NULL DEFAULT 'BOTH' CHECK(rankings IN ('BOTH','SINGLE')),
 ADD COLUMN primary_ranking text NOT NULL DEFAULT 'STANDARD' CHECK(primary_ranking IN ('STANDARD','ODDS'));
CREATE TABLE poll_odds_policy (
 poll_id uuid PRIMARY KEY REFERENCES match_poll(id) ON DELETE CASCADE,
 mode text NOT NULL CHECK(mode IN ('INFO','WAIT','LATE','SEPARATE')),
 state text NOT NULL DEFAULT 'WAITING' CHECK(state IN ('WAITING','READY','FALLBACK')),
 lock_at timestamptz NOT NULL,
 notice_message_id bigint,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX poll_odds_policy_waiting ON poll_odds_policy(state) WHERE state='WAITING';
CREATE TABLE provider_retry_state (
 provider text PRIMARY KEY,
 retry_after timestamptz NOT NULL
);
CREATE TABLE match_odds_search (
 match_id uuid PRIMARY KEY REFERENCES esport_match(id) ON DELETE CASCADE,
 first_team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
 second_team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
 series_kind text NOT NULL CHECK(series_kind IN ('BEST_OF','FIRST_TO','FIXED_MAPS')),
 series_size integer NOT NULL CHECK(series_size>0),
 scheduled_at timestamptz NOT NULL,
 bookmaker text NOT NULL DEFAULT '',
 search_window integer NOT NULL CHECK(search_window BETWEEN 1 AND 4),
 quote jsonb,
 checked_at timestamptz NOT NULL
);
CREATE TABLE odds_prediction_vote (
 poll_id uuid NOT NULL REFERENCES match_poll(id) ON DELETE CASCADE,
 user_id bigint NOT NULL REFERENCES telegram_user(id) ON UPDATE CASCADE,
 option_index integer NOT NULL,
 voted_at timestamptz NOT NULL,
 PRIMARY KEY(poll_id,user_id),
 FOREIGN KEY(poll_id,option_index) REFERENCES poll_option(poll_id,option_index)
);
-- +goose Down
ALTER TABLE poll_odds_snapshot DROP COLUMN observed_at;
DROP TABLE odds_prediction_vote;
DROP TABLE match_odds_search;
DROP TABLE provider_retry_state;
DROP TABLE poll_odds_policy;
ALTER TABLE chat_odds_setting DROP COLUMN publication_mode,DROP COLUMN rankings,DROP COLUMN primary_ranking;
