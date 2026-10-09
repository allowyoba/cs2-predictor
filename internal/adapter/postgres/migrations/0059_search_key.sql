-- +goose Up
-- Keep a folded search key beside the display name so nickname and Cyrillic queries can
-- find the same entity.
--
-- Go owns the folding rules; startup backfills existing rows. Empty keys fall back to
-- the stored name until that completes.
ALTER TABLE team ADD COLUMN search_key text NOT NULL DEFAULT '';
ALTER TABLE player ADD COLUMN search_key text NOT NULL DEFAULT '';

CREATE INDEX team_search_key_idx ON team (game_id, search_key);
CREATE INDEX player_search_key_idx ON player (game_id, search_key);

-- +goose Down
DROP INDEX IF EXISTS player_search_key_idx;
DROP INDEX IF EXISTS team_search_key_idx;
ALTER TABLE player DROP COLUMN IF EXISTS search_key;
ALTER TABLE team DROP COLUMN IF EXISTS search_key;
