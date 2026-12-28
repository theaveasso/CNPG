BEGIN;

REVOKE DELETE ON outbox FROM transfer_app;

DROP TABLE IF EXISTS job_runs;
DROP TYPE IF EXISTS job_status;

COMMIT;
