-- +goose Up
-- Store deployment-wide settings separately from chat and personal preferences. The
-- crest source applies to everyone viewing the same team.
--
-- Key/value rows suit these sparse settings without adding a column for each one.
CREATE TABLE bot_setting (
    key        text PRIMARY KEY,
    value      text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    -- Who set it, for the same reason miniapp_access records who decided:
    -- a deployment-wide switch nobody signed is one nobody can review.
    updated_by bigint
);

-- Carry the operators' own choice across, so a preference somebody
-- expressed today isn't dropped by moving where it lives. Any operator
-- having asked for HLTV is enough: they are the ones who would set it now.
INSERT INTO bot_setting (key, value)
SELECT 'crest_source', 'hltv'
 WHERE EXISTS (SELECT 1 FROM telegram_user WHERE prefer_hltv_logos);

ALTER TABLE telegram_user DROP COLUMN prefer_hltv_logos;

-- +goose Down
ALTER TABLE telegram_user ADD COLUMN prefer_hltv_logos boolean NOT NULL DEFAULT false;
DROP TABLE IF EXISTS bot_setting;
