-- +goose Up
-- Cache game logos locally so opening the app doesn't send image requests to an
-- external CDN. Use Valve's Steam artwork and the same paced mirror job as team crests.
--
-- Key rows by game code, as the app's tables and URLs already do.
CREATE TABLE game_logo_cache (
    game_code    text PRIMARY KEY,
    source_url   text NOT NULL,
    content_type text NOT NULL,
    bytes        bytea NOT NULL,
    digest       text NOT NULL,
    etag          text,
    last_modified text,
    -- Whether the mark itself is light, so the chip behind it can suit —
    -- the same measurement the crests get.
    is_light   boolean,
    fetched_at timestamptz NOT NULL DEFAULT now(),
    checked_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS game_logo_cache;
