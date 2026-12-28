BEGIN;

CREATE TYPE job_status AS ENUM ('running', 'succeeded', 'failed', 'stopped');

-- The same as the wallet's, because internal/platform/jobs uses both.
CREATE TABLE job_runs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job text NOT NULL,
    slot timestamptz,
    status job_status NOT NULL DEFAULT 'running',
    summary jsonb,
    error text NOT NULL DEFAULT '',
    started_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    CHECK ((status = 'running') = (finished_at IS NULL))
);

CREATE UNIQUE INDEX job_runs_running_idx ON job_runs (job) WHERE status = 'running';
CREATE INDEX job_runs_job_started_at_idx ON job_runs (job, started_at);

COMMENT ON COLUMN job_runs.slot IS 'When the run was due. Empty for a run started by hand.';
COMMENT ON COLUMN job_runs.summary IS 'What the run found or did.';

GRANT SELECT, INSERT, UPDATE, DELETE ON job_runs TO transfer_app;
-- Published events are deleted after a while.
GRANT DELETE ON outbox TO transfer_app;

COMMIT;
