-- +goose Up
ALTER TABLE target_subscription ADD COLUMN mode text NOT NULL DEFAULT 'OFFER_AND_MATCHES' CHECK (mode IN ('OFFER_AND_MATCHES','MATCHES_ONLY'));
CREATE TABLE target_follow_match (
 chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 kind text NOT NULL CHECK (kind IN ('TEAM','PLAYER')),
 target_id text NOT NULL,
 match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
 PRIMARY KEY(chat_id,kind,target_id,match_id)
);
CREATE INDEX target_follow_match_match_idx ON target_follow_match(match_id,chat_id);

-- +goose Down
DROP TABLE target_follow_match;
ALTER TABLE target_subscription DROP COLUMN mode;
