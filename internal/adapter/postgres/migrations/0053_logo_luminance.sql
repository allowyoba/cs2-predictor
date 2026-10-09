-- +goose Up
-- Measure crest brightness once when caching it, so the app can put a dark chip behind
-- a light mark and vice versa.
--
-- NULL means unmeasured or undecodable; keep the fallback rather than guess.
ALTER TABLE team_logo_cache ADD COLUMN is_light boolean;

-- +goose Down
ALTER TABLE team_logo_cache DROP COLUMN IF EXISTS is_light;
