-- +goose Up
CREATE TABLE pending_poll_closure (
    poll_id uuid PRIMARY KEY REFERENCES match_poll(id) ON DELETE CASCADE,
    revision uuid NOT NULL DEFAULT gen_random_uuid(),
    attempts integer NOT NULL DEFAULT 0,
    retry_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX pending_poll_closure_due ON pending_poll_closure(retry_at, poll_id);

-- +goose Down
DROP TABLE pending_poll_closure;
