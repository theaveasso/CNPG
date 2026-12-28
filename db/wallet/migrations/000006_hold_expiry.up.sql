BEGIN;

ALTER TABLE holds ADD COLUMN expires_at timestamptz;
ALTER TABLE holds ADD CONSTRAINT holds_expires_at_check CHECK (expires_at > created_at);

CREATE INDEX holds_expiring_idx ON holds (expires_at) WHERE status = 'held';

COMMIT;
