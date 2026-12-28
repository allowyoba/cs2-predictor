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

-- +goose Down
DROP TABLE shadow_request;
