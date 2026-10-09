-- +goose Up
-- Keep HLTV's roster-based country beside PandaScore's organisation country. Display
-- preferences choose the flag without overwriting either source.
ALTER TABLE team ADD COLUMN hltv_location text;

-- Default false — the match provider covers every game and every team,
-- while HLTV's ranking covers thirty Counter-Strike teams. A chat that
-- wants the better flags for the teams HLTV knows asks for them.
ALTER TABLE telegram_chat ADD COLUMN prefer_hltv_flags boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE team DROP COLUMN IF EXISTS hltv_location;
ALTER TABLE telegram_chat DROP COLUMN IF EXISTS prefer_hltv_flags;
