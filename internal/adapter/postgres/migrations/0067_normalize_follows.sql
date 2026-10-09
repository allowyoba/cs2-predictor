-- +goose Up
ALTER TABLE target_subscription
 ADD COLUMN id uuid NOT NULL DEFAULT gen_random_uuid(),
 ADD COLUMN team_id uuid REFERENCES team(id),
 ADD COLUMN player_id uuid REFERENCES player(id);
UPDATE target_subscription SET
 team_id=CASE WHEN kind='TEAM' THEN target_id::uuid END,
 player_id=CASE WHEN kind='PLAYER' THEN target_id::uuid END;
ALTER TABLE target_subscription
 ADD CONSTRAINT target_subscription_one_target CHECK ((team_id IS NULL) <> (player_id IS NULL)),
 ADD CONSTRAINT target_subscription_id_key UNIQUE(id),
 ADD CONSTRAINT target_subscription_chat_fk FOREIGN KEY(chat_id) REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE;

ALTER TABLE target_follow_match ADD COLUMN subscription_id uuid;
UPDATE target_follow_match fm SET subscription_id=s.id FROM target_subscription s
 WHERE s.chat_id=fm.chat_id AND s.kind=fm.kind AND s.target_id=fm.target_id;
ALTER TABLE target_follow_match
 ALTER COLUMN subscription_id SET NOT NULL,
 ADD CONSTRAINT target_follow_match_subscription_fk FOREIGN KEY(subscription_id) REFERENCES target_subscription(id) ON DELETE CASCADE;
ALTER TABLE target_follow_match DROP CONSTRAINT target_follow_match_pkey;
DROP INDEX target_follow_match_match_idx;
ALTER TABLE target_follow_match DROP COLUMN chat_id, DROP COLUMN kind, DROP COLUMN target_id;
ALTER TABLE target_follow_match ADD PRIMARY KEY(subscription_id,match_id);
CREATE INDEX target_follow_match_match_idx ON target_follow_match(match_id,subscription_id);

ALTER TABLE target_subscription DROP CONSTRAINT target_subscription_pkey;
DROP INDEX target_subscription_target_idx;
ALTER TABLE target_subscription DROP COLUMN kind, DROP COLUMN target_id, DROP COLUMN target_name;
ALTER TABLE target_follow_match DROP CONSTRAINT target_follow_match_subscription_fk;
ALTER TABLE target_subscription DROP CONSTRAINT target_subscription_id_key;
ALTER TABLE target_subscription ADD PRIMARY KEY(id), ADD UNIQUE(chat_id,team_id), ADD UNIQUE(chat_id,player_id);
ALTER TABLE target_follow_match ADD CONSTRAINT target_follow_match_subscription_fk FOREIGN KEY(subscription_id) REFERENCES target_subscription(id) ON DELETE CASCADE;
CREATE INDEX target_subscription_team_idx ON target_subscription(team_id,chat_id) WHERE team_id IS NOT NULL;
CREATE INDEX target_subscription_player_idx ON target_subscription(player_id,chat_id) WHERE player_id IS NOT NULL;
ALTER TABLE target_cross_sell_offer
 ADD CONSTRAINT target_cross_sell_chat_fk FOREIGN KEY(chat_id) REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 ADD CONSTRAINT target_cross_sell_event_fk FOREIGN KEY(event_id) REFERENCES tournament_event(id) ON DELETE CASCADE;
CREATE INDEX target_cross_sell_event_idx ON target_cross_sell_offer(event_id);

-- +goose Down
ALTER TABLE target_cross_sell_offer DROP CONSTRAINT target_cross_sell_chat_fk, DROP CONSTRAINT target_cross_sell_event_fk;
DROP INDEX target_cross_sell_event_idx;
ALTER TABLE target_subscription ADD COLUMN kind text, ADD COLUMN target_id text, ADD COLUMN target_name text NOT NULL DEFAULT '';
UPDATE target_subscription s SET kind=CASE WHEN team_id IS NOT NULL THEN 'TEAM' ELSE 'PLAYER' END,
 target_id=COALESCE(team_id,player_id)::text,
 target_name=COALESCE((SELECT name FROM team WHERE id=s.team_id),(SELECT nickname FROM player WHERE id=s.player_id),'');
ALTER TABLE target_subscription ALTER COLUMN kind SET NOT NULL, ALTER COLUMN target_id SET NOT NULL,
 ADD CHECK(kind IN ('TEAM','PLAYER'));
ALTER TABLE target_follow_match ADD COLUMN chat_id bigint, ADD COLUMN kind text, ADD COLUMN target_id text;
UPDATE target_follow_match fm SET chat_id=s.chat_id,kind=s.kind,target_id=s.target_id FROM target_subscription s WHERE s.id=fm.subscription_id;
ALTER TABLE target_follow_match DROP CONSTRAINT target_follow_match_subscription_fk, DROP CONSTRAINT target_follow_match_pkey;
DROP INDEX target_follow_match_match_idx;
ALTER TABLE target_follow_match DROP COLUMN subscription_id,
 ALTER COLUMN chat_id SET NOT NULL,ALTER COLUMN kind SET NOT NULL,ALTER COLUMN target_id SET NOT NULL,
 ADD CHECK(kind IN ('TEAM','PLAYER')),
 ADD PRIMARY KEY(chat_id,kind,target_id,match_id),
 ADD FOREIGN KEY(chat_id) REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE;
CREATE INDEX target_follow_match_match_idx ON target_follow_match(match_id,chat_id);
ALTER TABLE target_subscription DROP CONSTRAINT target_subscription_pkey, DROP CONSTRAINT target_subscription_one_target, DROP CONSTRAINT target_subscription_chat_fk;
ALTER TABLE target_subscription DROP COLUMN id, DROP COLUMN team_id, DROP COLUMN player_id;
ALTER TABLE target_subscription ADD PRIMARY KEY(chat_id,kind,target_id);
CREATE INDEX target_subscription_target_idx ON target_subscription(kind,target_id) WHERE active;
