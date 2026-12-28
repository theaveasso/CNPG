-- name: FanOut :execrows
-- Disabled endpoints get a row too: it waits until the owner enables them again.
INSERT INTO webhook_deliveries (endpoint_id, event_id, event_type, payload, trace_context)
SELECT id, @event_id::uuid, @event_type::text, @payload::bytea, @trace_context
FROM webhook_endpoints
WHERE owner_id = @owner_id AND @event_type::text = ANY (event_types)
ON CONFLICT (endpoint_id, event_id) DO NOTHING;

-- name: InsertDelivery :one
INSERT INTO webhook_deliveries (endpoint_id, event_id, event_type, payload, trace_context)
VALUES (@endpoint_id, @event_id, @event_type, @payload, @trace_context)
RETURNING id;

-- name: ClaimDue :many
-- Each endpoint gets at most per_endpoint deliveries at a time, and only one while it is
-- failing, so a slow or dead receiver can't use up the workers. SKIP LOCKED lets any
-- number of copies of the service share the queue.
WITH picked AS MATERIALIZED (
    SELECT due.id
    FROM webhook_endpoints e
    CROSS JOIN LATERAL (
        SELECT d.id, d.next_attempt_at
        FROM webhook_deliveries d
        WHERE d.endpoint_id = e.id AND d.state = 'pending' AND d.next_attempt_at <= now()
            AND (d.leased_until IS NULL OR d.leased_until <= now())
        ORDER BY d.next_attempt_at
        LIMIT greatest(0, CASE WHEN e.consecutive_failures > 0 THEN 1 ELSE @per_endpoint::bigint END - (
            SELECT count(*) FROM webhook_deliveries busy
            WHERE busy.endpoint_id = e.id AND busy.leased_until > now()
        ))
        FOR UPDATE SKIP LOCKED
    ) due
    WHERE e.disabled_at IS NULL
    ORDER BY due.next_attempt_at
    LIMIT @batch_size::bigint
)
UPDATE webhook_deliveries d
SET leased_until = now() + make_interval(secs => @lease_seconds::float8)
FROM picked, webhook_endpoints e
WHERE d.id = picked.id AND e.id = d.endpoint_id
RETURNING d.id, d.endpoint_id, d.event_id, d.event_type, d.payload, d.trace_context, d.attempts,
    d.leased_until::timestamptz AS leased_until, e.url,
    ARRAY(
        SELECT s.sealed FROM webhook_secrets s
        WHERE s.endpoint_id = e.id AND (s.expires_at IS NULL OR s.expires_at > now())
        ORDER BY s.expires_at DESC NULLS FIRST
    )::bytea[] AS sealed_secrets;

-- name: LockHealth :one
SELECT consecutive_failures, (disabled_at IS NOT NULL)::boolean AS disabled,
    coalesce(extract(epoch FROM now() - failing_since), 0)::float8 AS failing_seconds
FROM webhook_endpoints WHERE id = @id FOR UPDATE;

-- name: FinishAttempt :execrows
-- Only for the worker that still has the lease.
UPDATE webhook_deliveries
SET state = @state, attempts = attempts + 1, leased_until = NULL,
    next_attempt_at = now() + make_interval(secs => @retry_in_seconds::float8)
WHERE id = @id AND leased_until = @leased_until::timestamptz;

-- name: InsertAttempt :exec
INSERT INTO webhook_attempts (delivery_id, status, error, duration_ms)
VALUES (@delivery_id, sqlc.narg(status), @error, @duration_ms);

-- name: MarkHealthy :exec
UPDATE webhook_endpoints SET consecutive_failures = 0, failing_since = NULL
WHERE id = @id AND consecutive_failures > 0;

-- name: MarkFailing :exec
UPDATE webhook_endpoints
SET consecutive_failures = consecutive_failures + 1, failing_since = coalesce(failing_since, now())
WHERE id = @id;

-- name: DisableEndpoint :exec
UPDATE webhook_endpoints SET disabled_at = now(), disabled_reason = @reason
WHERE id = @id AND disabled_at IS NULL;

-- name: ListDeliveries :many
SELECT d.id, d.endpoint_id, d.event_id, d.event_type, d.state, d.attempts, d.next_attempt_at, d.created_at
FROM webhook_deliveries d
WHERE d.endpoint_id = @endpoint_id
    AND (sqlc.narg(state)::text IS NULL OR d.state = sqlc.narg(state))
    AND (sqlc.narg(before)::uuid IS NULL OR d.id < sqlc.narg(before))
ORDER BY d.id DESC
LIMIT @page_size;

-- name: GetDelivery :one
SELECT sqlc.embed(d), (e.disabled_at IS NOT NULL)::boolean AS endpoint_disabled
FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id
WHERE d.id = @id AND e.owner_id = @owner_id;

-- name: ListAttempts :many
SELECT * FROM webhook_attempts WHERE delivery_id = @delivery_id ORDER BY id DESC LIMIT @page_size;

-- name: LastAttempts :many
SELECT DISTINCT ON (delivery_id) * FROM webhook_attempts
WHERE delivery_id = ANY (@delivery_ids::uuid[])
ORDER BY delivery_id, id DESC;

-- name: Replay :execrows
UPDATE webhook_deliveries SET state = 'pending', attempts = 0, next_attempt_at = now(), leased_until = NULL
WHERE id = @id AND (leased_until IS NULL OR leased_until <= now());

-- name: DeleteOldDeliveries :execrows
DELETE FROM webhook_deliveries WHERE id IN (
    SELECT id FROM webhook_deliveries
    WHERE created_at < now() - make_interval(secs => @retention_seconds::float8)
        AND (leased_until IS NULL OR leased_until <= now())
    ORDER BY created_at
    LIMIT @batch_size
);
