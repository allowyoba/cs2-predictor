-- +goose Up
-- A team crest as a Telegram custom emoji, so a chat can show it beside the
-- team's name where an image can't go. One row per team: the emoji is
-- rebuilt when the cached crest it was made from changes.
CREATE TABLE team_emoji (
    team_id         uuid PRIMARY KEY REFERENCES team(id) ON DELETE CASCADE,
    -- source and logo_digest identify the cached crest the emoji was drawn
    -- from, so a new picture is noticed without comparing any bytes.
    source          text NOT NULL,
    logo_digest     text NOT NULL,
    sticker_set     text NOT NULL,
    -- custom_emoji_id is empty for a crest that couldn't be turned into an
    -- emoji (an SVG, say). The row is kept so the same crest isn't tried
    -- again on every pass; nothing reads an empty id as an emoji.
    custom_emoji_id text NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE team_emoji;
