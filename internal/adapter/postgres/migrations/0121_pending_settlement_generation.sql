-- +goose Up
CREATE SEQUENCE pending_match_settlement_generation_seq AS bigint;
ALTER TABLE pending_match_settlement ALTER COLUMN generation
    SET DEFAULT nextval('pending_match_settlement_generation_seq');
SELECT setval(
    'pending_match_settlement_generation_seq',
    GREATEST(COALESCE((SELECT max(generation) FROM pending_match_settlement), 0), 0) + 1,
    false
);

-- +goose Down
ALTER TABLE pending_match_settlement ALTER COLUMN generation SET DEFAULT 0;
DROP SEQUENCE pending_match_settlement_generation_seq;
