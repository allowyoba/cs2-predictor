-- +goose Up
CREATE TABLE recurring_job (
    name text PRIMARY KEY,
    schema_version integer NOT NULL CHECK (schema_version > 0),
    scheduled_at timestamptz NOT NULL,
    available_at timestamptz NOT NULL,
    revision bigint NOT NULL DEFAULT 0,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 3),
    lease_until timestamptz,
    finished_at timestamptz,
    failed_at timestamptz,
    failed_runs bigint NOT NULL DEFAULT 0,
    CHECK (lease_until IS NULL OR finished_at IS NULL)
);

-- +goose Down
DROP TABLE recurring_job;
