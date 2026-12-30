-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE team
    ADD CONSTRAINT team_game_external_key UNIQUE (provider_id, external_id, game_id),
    DROP CONSTRAINT team_provider_id_external_id_key;

ALTER TABLE player ADD CONSTRAINT player_id_game_key UNIQUE (id, game_id);
ALTER TABLE player_identity ADD COLUMN game_id smallint;
UPDATE player_identity i SET game_id=p.game_id FROM player p WHERE p.id=i.player_id;
ALTER TABLE player_identity
    ALTER COLUMN game_id SET NOT NULL,
    ADD CONSTRAINT player_identity_game_fk FOREIGN KEY (player_id,game_id)
        REFERENCES player(id,game_id) ON DELETE CASCADE,
    ADD CONSTRAINT player_identity_game_key UNIQUE (source,external_id,game_id),
    DROP CONSTRAINT player_identity_source_external_id_key,
    DROP CONSTRAINT player_identity_player_id_fkey;

-- The rollback image omits the game on insert.
-- +goose StatementBegin
CREATE FUNCTION supply_player_identity_game() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    SELECT game_id INTO NEW.game_id FROM player WHERE id=NEW.player_id;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER supply_player_identity_game BEFORE INSERT ON player_identity
    FOR EACH ROW WHEN (NEW.game_id IS NULL) EXECUTE FUNCTION supply_player_identity_game();

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- Restore both constraints before removing the game scope. Collisions abort the transaction.
ALTER TABLE team ADD CONSTRAINT team_provider_id_external_id_key UNIQUE (provider_id,external_id);
ALTER TABLE player_identity ADD CONSTRAINT player_identity_source_external_id_key UNIQUE (source,external_id);
DROP TRIGGER supply_player_identity_game ON player_identity;
DROP FUNCTION supply_player_identity_game();
ALTER TABLE player_identity
    ADD CONSTRAINT player_identity_player_id_fkey FOREIGN KEY (player_id) REFERENCES player(id) ON DELETE CASCADE,
    DROP COLUMN game_id;
ALTER TABLE player DROP CONSTRAINT player_id_game_key;
ALTER TABLE team DROP CONSTRAINT team_game_external_key;
