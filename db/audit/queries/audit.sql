-- name: Lock :exec
-- Records are added one at a time, because each one has the hash of the one before it.
SELECT pg_advisory_xact_lock(hashtextextended('audit_log', 0));

-- name: Head :one
SELECT seq, hash FROM audit_log
ORDER BY seq DESC
LIMIT 1;

-- name: InsertRecord :exec
INSERT INTO audit_log (seq, at, actor, action, target, details, client, request_id, trace_id, prev_hash, hash)
VALUES (@seq, @at, @actor, @action, @target, @details, @client, @request_id, @trace_id, @prev_hash, @hash);

-- name: ListAfter :many
SELECT * FROM audit_log
WHERE seq > @after
ORDER BY seq
LIMIT @page_size;
