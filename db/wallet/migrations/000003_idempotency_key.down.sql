BEGIN;

DROP INDEX idempotency_keys_expires_at_idx;

DROP TABLE IF EXISTS idempotency_keys;

DROP TYPE idempotency_status;

COMMIT;
