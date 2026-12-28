BEGIN;

-- For the metrics about the last 10 minutes.
CREATE INDEX webhook_attempts_time_idx ON webhook_attempts (attempted_at);

COMMIT;
