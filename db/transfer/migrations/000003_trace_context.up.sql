BEGIN;

ALTER TABLE transfers ADD COLUMN trace_context jsonb NOT NULL DEFAULT '{}';
ALTER TABLE outbox ADD COLUMN trace_context jsonb NOT NULL DEFAULT '{}';

COMMIT;
