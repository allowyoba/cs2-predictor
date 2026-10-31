-- +goose Up
ALTER TABLE score_award DROP CONSTRAINT score_award_poll_id_fkey, DROP CONSTRAINT score_award_user_id_fkey;
ALTER TABLE score_award ADD CONSTRAINT score_award_vote_fk FOREIGN KEY(poll_id,user_id)
REFERENCES prediction_vote(poll_id,user_id) ON DELETE CASCADE;

INSERT INTO telegram_user(id,display_name)
SELECT DISTINCT i.user_id,'Telegram user '||i.user_id::text FROM donation_invoice i
WHERE NOT EXISTS(SELECT 1 FROM telegram_user u WHERE u.id=i.user_id) ON CONFLICT DO NOTHING;
ALTER TABLE donation_invoice ADD CONSTRAINT donation_invoice_user_fk FOREIGN KEY(user_id) REFERENCES telegram_user(id);

-- Stage fallback names are local to an event, not global provider identifiers.
ALTER TABLE event_stage DROP CONSTRAINT event_stage_provider_id_external_id_key;
ALTER TABLE event_stage ADD UNIQUE(event_id,provider_id,external_id), ADD UNIQUE(id,event_id);
ALTER TABLE esport_match DROP CONSTRAINT esport_match_stage_id_fkey;
ALTER TABLE esport_match ADD CONSTRAINT esport_match_stage_event_fk FOREIGN KEY(stage_id,event_id) REFERENCES event_stage(id,event_id);

ALTER TABLE team_form ADD CONSTRAINT team_form_counts CHECK(wins>=0 AND losses>=0 AND sample>=wins+losses);
ALTER TABLE head_to_head ADD CONSTRAINT head_to_head_counts CHECK(team_a_wins>=0 AND team_b_wins>=0 AND sample>=team_a_wins+team_b_wins);
ALTER TABLE provider_request_budget ADD CONSTRAINT provider_budget_attempts CHECK(attempts>=0);
ALTER TABLE team_ranking_player ADD CONSTRAINT ranking_player_position CHECK(position>0), ADD CONSTRAINT ranking_player_name CHECK(player<>'');

CREATE INDEX match_team_team_match_idx ON match_team(team_id,match_id) INCLUDE(position);
CREATE INDEX prediction_vote_user_poll_idx ON prediction_vote(user_id,poll_id) INCLUDE(option_index);
DROP INDEX idx_vote_user;
CREATE INDEX poll_open_due_idx ON match_poll(closes_at) WHERE status='OPEN';
DROP INDEX idx_poll_due;
CREATE INDEX outbox_telegram_destination_idx ON outbox_event((payload->>'chatId'))
WHERE published_at IS NULL AND discarded_at IS NULL AND event_type LIKE 'telegram.%';
CREATE INDEX provider_http_cache_expiry_idx ON provider_http_cache(expires_at);

-- +goose Down
DROP INDEX provider_http_cache_expiry_idx;
DROP INDEX outbox_telegram_destination_idx;
CREATE INDEX idx_poll_due ON match_poll(status,closes_at);
DROP INDEX poll_open_due_idx;
CREATE INDEX idx_vote_user ON prediction_vote(user_id);
DROP INDEX prediction_vote_user_poll_idx;
DROP INDEX match_team_team_match_idx;
ALTER TABLE team_ranking_player DROP CONSTRAINT ranking_player_position, DROP CONSTRAINT ranking_player_name;
ALTER TABLE provider_request_budget DROP CONSTRAINT provider_budget_attempts;
ALTER TABLE head_to_head DROP CONSTRAINT head_to_head_counts;
ALTER TABLE team_form DROP CONSTRAINT team_form_counts;
ALTER TABLE esport_match DROP CONSTRAINT esport_match_stage_event_fk;
ALTER TABLE esport_match ADD CONSTRAINT esport_match_stage_id_fkey FOREIGN KEY(stage_id) REFERENCES event_stage(id);
-- If event-local stage names now collide, the old key cannot represent them; rollback must fail rather than rewrite provider identities.
ALTER TABLE event_stage DROP CONSTRAINT event_stage_event_id_provider_id_external_id_key, DROP CONSTRAINT event_stage_id_event_id_key;
ALTER TABLE event_stage ADD CONSTRAINT event_stage_provider_id_external_id_key UNIQUE(provider_id,external_id);
ALTER TABLE donation_invoice DROP CONSTRAINT donation_invoice_user_fk;
ALTER TABLE score_award DROP CONSTRAINT score_award_vote_fk;
ALTER TABLE score_award ADD CONSTRAINT score_award_poll_id_fkey FOREIGN KEY(poll_id) REFERENCES match_poll(id) ON DELETE CASCADE,
ADD CONSTRAINT score_award_user_id_fkey FOREIGN KEY(user_id) REFERENCES telegram_user(id);
