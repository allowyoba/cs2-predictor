-- +goose Up
CREATE TABLE odds_vote_revision (
 poll_id uuid NOT NULL,
 user_id bigint NOT NULL,
 voted_at timestamptz NOT NULL,
 option_index integer NOT NULL,
 PRIMARY KEY (poll_id,user_id,voted_at),
 FOREIGN KEY (poll_id,user_id) REFERENCES odds_prediction_vote(poll_id,user_id) ON UPDATE CASCADE ON DELETE CASCADE,
 FOREIGN KEY (poll_id,option_index) REFERENCES poll_option(poll_id,option_index)
);
-- +goose Down
DROP TABLE odds_vote_revision;
