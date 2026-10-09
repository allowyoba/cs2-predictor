-- +goose Up
-- Keep provider and HLTV crests side by side so display preferences can switch sources
-- without refetching. The provider covers all games; HLTV adds ranked Counter-Strike
-- teams.
ALTER TABLE team
    ADD COLUMN logo_url      text,
    ADD COLUMN hltv_logo_url text;

-- +goose Down
ALTER TABLE team
    DROP COLUMN IF EXISTS logo_url,
    DROP COLUMN IF EXISTS hltv_logo_url;
