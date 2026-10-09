-- +goose Up
CREATE TABLE donation_invoice (
 id uuid PRIMARY KEY,
 user_id bigint NOT NULL,
 stars integer NOT NULL CHECK (stars BETWEEN 1 AND 2500),
 created_at timestamptz NOT NULL,
 telegram_charge_id text UNIQUE,
 paid_at timestamptz
);
CREATE INDEX donation_invoice_user_idx ON donation_invoice(user_id,created_at);

-- +goose Down
DROP TABLE donation_invoice;
