BEGIN;

-- A transfer's hold has the transfer's ID, so this is the transfer the money is a refund of.
ALTER TABLE holds ADD COLUMN refund_of uuid REFERENCES holds (id);
ALTER TABLE holds ADD CONSTRAINT holds_refund_of_check CHECK (refund_of <> id);

CREATE INDEX holds_refund_of_idx ON holds (refund_of) WHERE refund_of IS NOT NULL;

COMMIT;
