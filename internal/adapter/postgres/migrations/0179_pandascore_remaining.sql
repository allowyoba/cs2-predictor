-- +goose Up
ALTER TABLE pandascore_request
    ADD COLUMN reservation bigint GENERATED ALWAYS AS IDENTITY,
    ADD COLUMN outstanding boolean NOT NULL DEFAULT false,
    ADD COLUMN overlap integer NOT NULL DEFAULT 0,
    ADD COLUMN remaining integer CHECK (remaining >= 0);
CREATE UNIQUE INDEX pandascore_request_reservation ON pandascore_request(reservation);

-- +goose Down
DROP INDEX pandascore_request_reservation;
ALTER TABLE pandascore_request DROP COLUMN remaining, DROP COLUMN overlap,
    DROP COLUMN outstanding, DROP COLUMN reservation;
