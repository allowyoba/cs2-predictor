-- +goose Up
ALTER TABLE chat_odds_setting DROP CONSTRAINT chat_odds_setting_publication_mode_check,
 ADD CONSTRAINT chat_odds_setting_publication_mode_check CHECK(publication_mode IN ('INFO','WAIT','LATE','SEPARATE','INSTANT'));
ALTER TABLE poll_odds_policy DROP CONSTRAINT poll_odds_policy_mode_check,
 ADD CONSTRAINT poll_odds_policy_mode_check CHECK(mode IN ('INFO','WAIT','LATE','SEPARATE','INSTANT'));

-- +goose Down
-- Never rewrite published terms. Roll back only before the new mode is in use.
ALTER TABLE poll_odds_policy DROP CONSTRAINT poll_odds_policy_mode_check,
 ADD CONSTRAINT poll_odds_policy_mode_check CHECK(mode IN ('INFO','WAIT','LATE','SEPARATE'));
ALTER TABLE chat_odds_setting DROP CONSTRAINT chat_odds_setting_publication_mode_check,
 ADD CONSTRAINT chat_odds_setting_publication_mode_check CHECK(publication_mode IN ('INFO','WAIT','LATE','SEPARATE'));
