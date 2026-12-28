-- name: IsDue :one
-- A run by hand after the slot counts too.
SELECT (NOT EXISTS (
    SELECT 1 FROM job_runs r
    WHERE r.job = @job AND r.status = 'succeeded'
        AND (r.slot >= @slot::timestamptz OR r.started_at >= @slot::timestamptz)
) AND (
    SELECT count(*) FROM job_runs t
    WHERE t.job = @job AND t.slot = @slot::timestamptz
) < @max_attempts::int)::bool AS due;

-- name: StopLeftovers :execrows
UPDATE job_runs
SET status = 'stopped', error = 'the process running it went away', finished_at = now()
WHERE job = @job AND status = 'running';

-- name: StartRun :one
INSERT INTO job_runs (job, slot)
VALUES (@job, @slot)
RETURNING id;

-- name: FinishRun :execrows
UPDATE job_runs
SET status = @status, summary = @summary, error = @error, finished_at = now()
WHERE id = @id AND status = 'running';

-- name: LastSuccess :one
SELECT coalesce(max(greatest(started_at, slot)), 'epoch')::timestamptz AS at
FROM job_runs
WHERE job = @job AND status = 'succeeded';

-- name: DeleteOldRuns :execrows
DELETE FROM job_runs
WHERE id IN (
    SELECT r.id FROM job_runs r
    WHERE r.finished_at < now() - make_interval(secs => @older_than_seconds::float8)
    ORDER BY r.id
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED);
