-- +goose Up
ALTER TABLE match_settlement ADD COLUMN exact_points integer NOT NULL DEFAULT 0;

UPDATE match_settlement s
SET exact_points = CASE m.series_kind WHEN 'BEST_OF' THEN m.series_size / 2 + 1 ELSE m.series_size END
FROM match_poll p JOIN esport_match m ON m.id = p.match_id
WHERE p.id = s.poll_id;

-- +goose Down
ALTER TABLE match_settlement DROP COLUMN exact_points;
