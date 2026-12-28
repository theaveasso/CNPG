BEGIN;

DROP INDEX transfers_unfinished_idx;
ALTER TABLE transfers DROP CONSTRAINT transfers_check1;
ALTER TABLE transfers ALTER COLUMN status DROP DEFAULT;

ALTER TYPE transfer_status RENAME TO transfer_status_old;
CREATE TYPE transfer_status AS ENUM ('pending', 'held', 'completed', 'failed');
ALTER TABLE transfers ALTER COLUMN status TYPE transfer_status USING status::text::transfer_status;
DROP TYPE transfer_status_old;

ALTER TABLE transfers ALTER COLUMN status SET DEFAULT 'pending';
ALTER TABLE transfers ADD CONSTRAINT transfers_check1 CHECK ((status = 'failed') = (failure_code <> ''));
CREATE INDEX transfers_unfinished_idx ON transfers (locked_until)
    WHERE status IN ('pending', 'held');

COMMIT;
