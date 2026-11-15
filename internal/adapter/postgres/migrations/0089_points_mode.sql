-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN points_mode text NOT NULL DEFAULT 'current'
    CHECK (points_mode IN ('current', 'distance', 'exact'));
ALTER TABLE match_poll ADD COLUMN points_mode text NOT NULL DEFAULT 'current'
    CHECK (points_mode IN ('current', 'distance', 'exact'));

ALTER TABLE score_award DROP CONSTRAINT score_award_points_check;
ALTER TABLE score_award ADD CONSTRAINT score_award_points_check CHECK (points >= 0);

-- +goose Down
DELETE FROM score_award WHERE points = 0 OR kind = 'DISTANCE';
ALTER TABLE score_award DROP CONSTRAINT score_award_points_check;
ALTER TABLE score_award ADD CONSTRAINT score_award_points_check CHECK (points > 0);
ALTER TABLE match_poll DROP COLUMN points_mode;
ALTER TABLE telegram_chat DROP COLUMN points_mode;
