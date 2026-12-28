BEGIN;

ALTER TABLE transfers DROP COLUMN refund_of;

COMMIT;
