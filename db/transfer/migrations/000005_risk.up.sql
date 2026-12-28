BEGIN;

ALTER TABLE transfers ADD COLUMN review_expires_at timestamptz;
ALTER TABLE transfers ADD COLUMN receiver_id uuid;
ALTER TABLE transfers ADD CONSTRAINT transfers_review_check
    CHECK (status <> 'in_review' OR review_expires_at IS NOT NULL);

ALTER TABLE transfers DROP CONSTRAINT transfers_check1;
ALTER TABLE transfers ADD CONSTRAINT transfers_failure_check
    CHECK ((status IN ('releasing', 'failed')) = (failure_code <> ''));

DROP INDEX transfers_unfinished_idx;
CREATE INDEX transfers_unfinished_idx ON transfers (locked_until)
    WHERE status IN ('pending', 'held', 'releasing');
CREATE INDEX transfers_in_review_idx ON transfers (review_expires_at)
    WHERE status = 'in_review';

CREATE INDEX transfers_owner_idx ON transfers (owner_id, created_at DESC, id DESC);
CREATE INDEX transfers_receiver_idx ON transfers (receiver_id, created_at DESC, id DESC)
    WHERE status = 'completed';
CREATE INDEX transfers_paid_idx ON transfers (owner_id, to_wallet_id)
    WHERE status = 'completed';

-- Every decision about a transfer. Rows are only ever added.
CREATE TABLE risk_decisions (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transfer_id uuid NOT NULL REFERENCES transfers (id),
    decision text NOT NULL CHECK (decision IN ('allow', 'review', 'deny', 'approve', 'reject', 'expire')),
    findings jsonb NOT NULL DEFAULT '[]',
    signals jsonb NOT NULL DEFAULT '{}',
    decided_by uuid,
    note text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((decision IN ('approve', 'reject')) = (decided_by IS NOT NULL))
);

CREATE INDEX risk_decisions_transfer_idx ON risk_decisions (transfer_id, id);

-- A transfer is screened once, however often it is retried.
CREATE UNIQUE INDEX risk_decisions_screened_idx ON risk_decisions (transfer_id)
    WHERE decision IN ('allow', 'review', 'deny');

-- These may have money on hold already, so they can't be refused anymore.
INSERT INTO risk_decisions (transfer_id, decision, note)
SELECT id, 'allow', 'started before risk checks' FROM transfers WHERE status = 'pending';

COMMIT;
