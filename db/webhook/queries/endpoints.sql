-- name: LockOwner :exec
-- One at a time per owner, so two requests can't both take the last free place.
SELECT pg_advisory_xact_lock(hashtextextended(cast(@owner_id::uuid AS text), 0));

-- name: CountEndpoints :one
SELECT count(*) FROM webhook_endpoints WHERE owner_id = @owner_id;

-- name: InsertEndpoint :exec
INSERT INTO webhook_endpoints (id, owner_id, url, event_types)
VALUES (@id, @owner_id, @url, @event_types);

-- name: ListEndpoints :many
SELECT * FROM webhook_endpoints
WHERE owner_id = @owner_id AND id = coalesce(sqlc.narg(id)::uuid, id)
ORDER BY created_at, id;

-- name: ListOldSecrets :many
SELECT endpoint_id, expires_at FROM webhook_secrets
WHERE endpoint_id = ANY (@endpoint_ids::uuid[]) AND expires_at > now()
ORDER BY expires_at;

-- name: UpdateEndpoint :execrows
-- A new URL starts with a clean record.
UPDATE webhook_endpoints SET
    url = coalesce(sqlc.narg(url), url),
    event_types = coalesce(sqlc.narg(event_types), event_types),
    consecutive_failures = CASE WHEN url = coalesce(sqlc.narg(url), url) THEN consecutive_failures ELSE 0 END,
    failing_since = CASE WHEN url = coalesce(sqlc.narg(url), url) THEN failing_since END
WHERE id = @id AND owner_id = @owner_id;

-- name: DeleteEndpoint :execrows
DELETE FROM webhook_endpoints WHERE id = @id AND owner_id = @owner_id;

-- name: LockEndpoint :one
SELECT * FROM webhook_endpoints WHERE id = @id AND owner_id = @owner_id FOR UPDATE;

-- name: EnableEndpoint :exec
UPDATE webhook_endpoints
SET disabled_at = NULL, disabled_reason = '', consecutive_failures = 0, failing_since = NULL
WHERE id = @id;

-- name: ReleaseHeld :exec
-- What waited while the endpoint was disabled is due now, with every retry ahead of it.
UPDATE webhook_deliveries SET attempts = 0, next_attempt_at = least(next_attempt_at, now())
WHERE endpoint_id = @endpoint_id AND state = 'pending'
    AND (leased_until IS NULL OR leased_until <= now());

-- name: InsertSecret :exec
INSERT INTO webhook_secrets (endpoint_id, sealed) VALUES (@endpoint_id, @sealed);

-- name: ExpireSecrets :exec
-- One that was already on its way out never gets more time.
UPDATE webhook_secrets
SET expires_at = least(expires_at, now() + make_interval(secs => @overlap_seconds::float8))
WHERE endpoint_id = @endpoint_id;

-- name: DeleteExpiredSecrets :exec
DELETE FROM webhook_secrets WHERE endpoint_id = @endpoint_id AND expires_at <= now();

-- name: CountSecrets :one
SELECT count(*) FROM webhook_secrets WHERE endpoint_id = @endpoint_id;

-- name: AnySecret :one
SELECT endpoint_id, sealed FROM webhook_secrets LIMIT 1;
