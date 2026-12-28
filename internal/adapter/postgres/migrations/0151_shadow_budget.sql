-- +goose Up
CREATE TABLE shadow_request (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 provider text NOT NULL,
 requested_at timestamptz NOT NULL,
 units integer NOT NULL CHECK(units > 0),
 compressed_bytes bigint NOT NULL CHECK(compressed_bytes >= 0),
 finished boolean NOT NULL DEFAULT false
);
CREATE INDEX shadow_request_window ON shadow_request(provider,requested_at);

CREATE TABLE shadow_account (
 provider text PRIMARY KEY,
 observed_at timestamptz NOT NULL,
 reset_at timestamptz NOT NULL CHECK(reset_at>observed_at),
 remaining integer NOT NULL CHECK(remaining>=0),
 bytes_remaining bigint NOT NULL DEFAULT 0 CHECK(bytes_remaining>=0)
);
CREATE TABLE shadow_catalog_observation (
 provider text NOT NULL,
 match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
 team_a uuid NOT NULL,
 team_b uuid NOT NULL,
 scheduled_at timestamptz NOT NULL,
 series_kind text NOT NULL,
 series_size integer NOT NULL,
 observed_at timestamptz NOT NULL,
 outcome text NOT NULL CHECK(outcome IN ('missing','ambiguous','candidate','matched')),
 PRIMARY KEY(provider,match_id,observed_at)
);
-- +goose Down
DROP TABLE shadow_catalog_observation;
DROP TABLE shadow_account;
DROP TABLE shadow_request;
