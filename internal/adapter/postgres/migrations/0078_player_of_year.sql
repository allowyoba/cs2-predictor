-- +goose Up
CREATE TABLE annual_election (
 chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 year integer NOT NULL CHECK (year BETWEEN 2000 AND 9999),
 round integer NOT NULL CHECK (round IN (1,2)),
 candidates jsonb NOT NULL,
 topic_id bigint,
 poll_id text UNIQUE,
 message_id bigint NOT NULL DEFAULT 0,
 deadline timestamptz NOT NULL,
 closed boolean NOT NULL DEFAULT false,
 counts jsonb NOT NULL DEFAULT '[]',
 last_update_id bigint NOT NULL DEFAULT -1,
 finished boolean NOT NULL DEFAULT false,
 winner_id bigint,
 PRIMARY KEY(chat_id,year,round),
 CHECK (winner_id IS NULL OR finished)
);
CREATE INDEX annual_election_pending_idx ON annual_election(deadline) WHERE NOT finished;
CREATE UNIQUE INDEX annual_election_award_idx ON annual_election(chat_id,year) WHERE winner_id IS NOT NULL;
-- +goose Down
DROP TABLE annual_election;
