-- +goose Up
ALTER TABLE match_settlement ADD COLUMN needs_vote_recount boolean NOT NULL DEFAULT false;
ALTER TABLE pending_match_settlement ADD COLUMN generation bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE pending_match_settlement DROP COLUMN generation;
ALTER TABLE match_settlement DROP COLUMN needs_vote_recount;
