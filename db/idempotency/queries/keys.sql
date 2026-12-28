-- name: ClaimKey :execrows
INSERT INTO idempotency_keys (scope, key, fingerprint, expires_at)
VALUES (@scope, @key, @fingerprint, now() + make_interval(secs => @ttl_seconds::int))
ON CONFLICT (scope, key) DO NOTHING;

-- name: LockKey :one
SELECT
    fingerprint,
    status,
    response_code,
    response_body,
    (locked_at < now() - make_interval(secs => @lease_seconds::int))::boolean AS abandoned
FROM idempotency_keys
WHERE scope = @scope AND key = @key
FOR UPDATE;

-- name: TakeOverKey :exec
UPDATE idempotency_keys
SET locked_at = now()
WHERE scope = @scope AND key = @key;

-- name: CompleteKey :execrows
UPDATE idempotency_keys
SET status = 'completed', response_code = @response_code, response_body = @response_body, completed_at = now()
WHERE scope = @scope AND key = @key AND status = 'in_progress';

-- name: ReleaseKey :exec
DELETE FROM idempotency_keys
WHERE scope = @scope AND key = @key AND status = 'in_progress';

-- name: DeleteExpiredKeys :execrows
DELETE FROM idempotency_keys
WHERE (scope, key) IN (
    SELECT k.scope, k.key FROM idempotency_keys k
    WHERE k.expires_at < now()
    ORDER BY k.expires_at
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED);
