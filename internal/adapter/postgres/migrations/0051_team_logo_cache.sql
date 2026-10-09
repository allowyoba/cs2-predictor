-- +goose Up
-- Cache crests locally so viewers don't send image requests or their IP addresses to
-- external CDNs. LogoMirror fetches them slowly, one at a time.
--
-- Store the small image blobs in PostgreSQL so the existing database backup covers
-- them too.
CREATE TABLE team_logo_cache (
    team_id      uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
    source       text NOT NULL,
    -- source_url is what was fetched, so a rebrand (a new URL for the same
    -- team) is noticed without re-downloading anything that hasn't moved.
    source_url   text NOT NULL,
    content_type text NOT NULL,
    bytes        bytea NOT NULL,
    -- digest is the content hash, used as the cache-busting token in the
    -- URL the app renders. It lets the image be served immutable: a new
    -- crest is a new URL, so nothing has to guess at expiry times.
    digest       text NOT NULL,
    -- etag/last_modified are the CDN's own answers, kept so a later check
    -- can be conditional: "has this changed?" costs a 304 and no bytes,
    -- where a plain re-download costs the whole image every time.
    etag          text,
    last_modified text,
    fetched_at    timestamptz NOT NULL DEFAULT now(),
    -- checked_at is when we last asked, whether or not anything came back.
    -- Separate from fetched_at so a run of unchanged answers doesn't read
    -- as a crest that keeps being re-downloaded.
    checked_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (team_id, source)
);

-- The revalidation query looks for the least recently checked crests among
-- teams about to play.
CREATE INDEX team_logo_cache_checked_idx ON team_logo_cache (checked_at);

-- +goose Down
DROP TABLE IF EXISTS team_logo_cache;
