-- +goose Up
ALTER TABLE telegram_user ADD COLUMN favorite_reminders_only boolean NOT NULL DEFAULT false;

CREATE TABLE favorite_team (
    user_id bigint NOT NULL REFERENCES telegram_user(id) ON DELETE CASCADE,
    team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id,team_id)
);
CREATE INDEX favorite_team_by_team ON favorite_team(team_id);

-- +goose Down
DROP TABLE favorite_team;
ALTER TABLE telegram_user DROP COLUMN favorite_reminders_only;
