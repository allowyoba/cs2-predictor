-- +goose Up
CREATE TABLE major_final_setting (
 chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 event_id uuid NOT NULL REFERENCES tournament_event(id) ON DELETE CASCADE,
 PRIMARY KEY (chat_id, event_id)
);
CREATE TABLE major_final_award (
 chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON UPDATE CASCADE ON DELETE CASCADE,
 event_id uuid NOT NULL REFERENCES tournament_event(id) ON DELETE CASCADE,
 user_id bigint NOT NULL REFERENCES telegram_user(id) ON DELETE CASCADE,
 PRIMARY KEY (chat_id, event_id, user_id)
);
CREATE INDEX major_final_award_user_idx ON major_final_award(user_id);
CREATE TABLE private_menu_message (
 chat_id bigint NOT NULL CHECK (chat_id > 0),
 message_id bigint NOT NULL,
 locale text NOT NULL,
 created_at timestamptz NOT NULL,
 last_activity timestamptz NOT NULL,
 PRIMARY KEY (chat_id, message_id)
);
CREATE INDEX private_menu_message_created_idx ON private_menu_message(created_at);

-- +goose Down
DROP TABLE private_menu_message;
DROP TABLE major_final_award;
DROP TABLE major_final_setting;
