-- +goose Up
ALTER TABLE match_poll ADD COLUMN bot_managed_deadline boolean NOT NULL DEFAULT false;
ALTER TABLE esport_match ADD COLUMN poll_checked_deadline timestamptz, ADD COLUMN poll_schedule_observed_at timestamptz;
CREATE TABLE pandascore_request (
    token_hash text NOT NULL,
    requested_at timestamptz NOT NULL,
    deadline_check boolean NOT NULL
);
CREATE INDEX pandascore_request_window ON pandascore_request(token_hash, requested_at);
CREATE TABLE pandascore_cooldown (
    token_hash text PRIMARY KEY,
    until_at timestamptz NOT NULL
);

CREATE TABLE prediction_vote_revision (
    revision_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    poll_id uuid NOT NULL REFERENCES match_poll(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES telegram_user(id) ON DELETE CASCADE,
    option_index integer,
    recorded_at timestamptz NOT NULL
);
CREATE INDEX prediction_vote_revision_lookup
    ON prediction_vote_revision(poll_id, user_id, recorded_at DESC, revision_id DESC);

-- +goose Down
DROP TABLE prediction_vote_revision;
DROP TABLE pandascore_cooldown;
DROP TABLE pandascore_request;
ALTER TABLE esport_match DROP COLUMN poll_checked_deadline, DROP COLUMN poll_schedule_observed_at;
ALTER TABLE match_poll DROP COLUMN bot_managed_deadline;
