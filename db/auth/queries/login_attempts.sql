-- name: LockAttempts :one
-- Makes the row if there is none. Failures from more than forget_after_seconds ago don't count.
INSERT INTO login_attempts AS a (kind, key)
VALUES (@kind, sha256(convert_to(lower(@name::text), 'UTF8')))
ON CONFLICT (kind, key) DO UPDATE SET
    failures = CASE WHEN a.last_at < clock_timestamp() - make_interval(secs => @forget_after_seconds::float8) THEN 0 ELSE a.failures END
RETURNING key, failures, extract(epoch FROM blocked_until - clock_timestamp())::float8 AS blocked_seconds;

-- name: CountAttempt :exec
UPDATE login_attempts
SET failures = @failures, last_at = clock_timestamp(), blocked_until = clock_timestamp() + make_interval(secs => @block_seconds::float8)
WHERE kind = @kind AND key = @key;

-- name: ForgiveAttempt :exec
UPDATE login_attempts
SET failures = greatest(failures - 1, 0), blocked_until = clock_timestamp()
WHERE kind = 'address' AND key = @key;

-- name: ClearAttempts :exec
DELETE FROM login_attempts
WHERE kind = 'account' AND key = @key;

-- name: DeleteOldAttempts :execrows
DELETE FROM login_attempts
WHERE (kind, key) IN (
    SELECT a.kind, a.key FROM login_attempts a
    WHERE a.last_at < now() - make_interval(secs => @older_than_seconds::float8)
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED);
