BEGIN;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM transfers WHERE status IN ('in_review', 'releasing')) THEN
        RAISE EXCEPTION 'some transfers still have money on hold: finish every review first';
    END IF;
END;
$$;

DROP TABLE risk_decisions;

DROP INDEX transfers_paid_idx;
DROP INDEX transfers_receiver_idx;
DROP INDEX transfers_owner_idx;
DROP INDEX transfers_in_review_idx;
DROP INDEX transfers_unfinished_idx;
CREATE INDEX transfers_unfinished_idx ON transfers (locked_until)
    WHERE status IN ('pending', 'held');

ALTER TABLE transfers DROP CONSTRAINT transfers_failure_check;
ALTER TABLE transfers ADD CONSTRAINT transfers_check1 CHECK ((status = 'failed') = (failure_code <> ''));

ALTER TABLE transfers DROP CONSTRAINT transfers_review_check;
ALTER TABLE transfers DROP COLUMN receiver_id;
ALTER TABLE transfers DROP COLUMN review_expires_at;

COMMIT;
