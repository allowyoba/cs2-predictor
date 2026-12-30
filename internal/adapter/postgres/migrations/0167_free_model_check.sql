-- +goose Up
CREATE TABLE free_model_check (
    provider text NOT NULL,
    model text NOT NULL,
    policy integer NOT NULL,
    checked_at timestamptz NOT NULL,
    PRIMARY KEY (provider, model, policy)
);

-- +goose Down
DROP TABLE free_model_check;
