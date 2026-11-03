-- +goose Up
CREATE TABLE achievement_progress (
 chat_id bigint NOT NULL,
 user_id bigint NOT NULL,
 kind text NOT NULL CHECK (kind IN ('correct', 'gold')),
 high_water integer NOT NULL DEFAULT 0,
 updated_at timestamptz NOT NULL,
 PRIMARY KEY (chat_id, user_id, kind)
);
CREATE INDEX score_award_user_poll_idx ON score_award(user_id, poll_id) INCLUDE (kind);
-- Existing totals establish the baseline without retrospective announcements.
INSERT INTO achievement_progress
SELECT p.chat_id, a.user_id, 'correct', COUNT(*), now()
FROM score_award a JOIN match_poll p ON p.id = a.poll_id
WHERE a.kind IN ('EXACT_SCORE', 'OUTCOME') GROUP BY p.chat_id, a.user_id;
INSERT INTO achievement_progress
SELECT chat_id, user_id, 'gold', COUNT(*), now()
FROM event_medal WHERE place = 1 GROUP BY chat_id, user_id;

-- +goose Down
DROP TABLE achievement_progress;
DROP INDEX score_award_user_poll_idx;
