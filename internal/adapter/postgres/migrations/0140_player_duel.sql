-- +goose Up
CREATE TABLE player_duel (
    id uuid PRIMARY KEY,
    chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON DELETE CASCADE,
    host_id bigint NOT NULL REFERENCES telegram_user(id) ON DELETE CASCADE,
    guest_id bigint REFERENCES telegram_user(id) ON DELETE CASCADE,
    scope text NOT NULL CHECK (scope IN ('day', 'event', 'picks')),
    event_id uuid REFERENCES tournament_event(id) ON DELETE CASCADE,
    day_start timestamptz,
    day_end timestamptz,
    zone text NOT NULL,
    initial_polls uuid[] NOT NULL CHECK (cardinality(initial_polls)>0),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    accepted_at timestamptz,
    revoked_at timestamptz,
    CHECK (host_id > 0 AND guest_id > 0 AND guest_id <> host_id AND chat_id < 0),
    CHECK ((scope='event') = (event_id IS NOT NULL)),
    CHECK ((scope='day') = (day_start IS NOT NULL) AND (day_start IS NULL) = (day_end IS NULL)),
    CHECK (day_start < day_end),
    CHECK (expires_at > created_at AND accepted_at < expires_at AND accepted_at >= created_at),
    CHECK ((guest_id IS NULL) = (accepted_at IS NULL)),
    CHECK (revoked_at IS NULL OR accepted_at IS NULL)
);
CREATE INDEX player_duel_host ON player_duel(chat_id, host_id, created_at DESC) WHERE revoked_at IS NULL;
CREATE INDEX player_duel_guest ON player_duel(chat_id, guest_id, created_at DESC) WHERE guest_id IS NOT NULL;

-- +goose Down
DROP TABLE player_duel;
