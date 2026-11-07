-- +goose Up
CREATE TABLE rendered_card (
    cache_key text PRIMARY KEY,
    mime text NOT NULL,
    filename text NOT NULL,
    data bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE rendered_card;
