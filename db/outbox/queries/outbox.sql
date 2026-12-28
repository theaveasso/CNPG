-- name: LockUnpublished :many
SELECT seq, event_id, subject, payload, trace_context
FROM outbox
WHERE published_at IS NULL
ORDER BY seq
LIMIT @batch_size
FOR UPDATE SKIP LOCKED;

-- name: MarkPublished :exec
UPDATE outbox
SET published_at = now()
WHERE seq = ANY(@seq::bigint[]);
