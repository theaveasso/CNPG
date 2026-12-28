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

-- name: DeletePublished :execrows
DELETE FROM outbox
WHERE seq IN (
    SELECT o.seq FROM outbox o
    WHERE o.published_at < now() - make_interval(secs => @older_than_seconds::float8)
    ORDER BY o.seq
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED);
