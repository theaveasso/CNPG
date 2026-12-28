BEGIN;

ALTER TABLE transfers ADD COLUMN refund_of uuid REFERENCES transfers (id);
ALTER TABLE transfers ADD CONSTRAINT transfers_refund_check CHECK (refund_of <> id);

CREATE INDEX transfers_refund_of_idx ON transfers (refund_of) WHERE refund_of IS NOT NULL;

COMMIT;
