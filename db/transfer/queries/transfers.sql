-- name: CreateTransfer :exec
-- One user's transfers take turns, and get their time once they have it. So whoever reads one
-- also sees every earlier one, which counting for the risk limits needs.
INSERT INTO transfers (id, owner_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, trace_context, refund_of, created_at)
VALUES (@id, @owner_id, @idempotency_key, @from_wallet_id, @to_wallet_id, @amount, @currency, @trace_context, @refund_of, (
    SELECT clock_timestamp()
    FROM (SELECT pg_advisory_xact_lock(hashtextextended('transfers of ' || @owner_id::uuid, 0))) AS turn
))
ON CONFLICT (owner_id, idempotency_key) DO NOTHING;

-- name: GetTransferByKey :one
SELECT * FROM transfers
WHERE owner_id = @owner_id AND idempotency_key = @idempotency_key;

-- name: GetTransfer :one
SELECT * FROM transfers
WHERE id = @id;

-- name: LockTransfer :one
SELECT * FROM transfers
WHERE id = @id
FOR UPDATE;

-- name: ListSent :many
SELECT * FROM transfers
WHERE owner_id = @owner_id
    AND (sqlc.narg('status')::transfer_status IS NULL OR status = sqlc.narg('status'))
    AND (created_at, id) < (@before_time::timestamptz, @before_id::uuid)
ORDER BY created_at DESC, id DESC
LIMIT @page_size;

-- name: ListReceived :many
SELECT * FROM transfers
WHERE receiver_id = @receiver_id::uuid AND status = 'completed'
    AND (created_at, id) < (@before_time::timestamptz, @before_id::uuid)
ORDER BY created_at DESC, id DESC
LIMIT @page_size;

-- name: ClaimTransfer :one
UPDATE transfers
SET locked_until = now() + make_interval(secs => @lease_seconds)
WHERE id = @id AND locked_until <= now()
    AND (status IN ('pending', 'held', 'releasing') OR (status = 'in_review' AND review_expires_at <= now()))
RETURNING *;

-- name: MoveTransfer :one
UPDATE transfers
SET status = @status::transfer_status, failure_code = @failure_code, updated_at = now(),
    review_expires_at = CASE WHEN @status::transfer_status = 'in_review'
        THEN now() + make_interval(secs => @review_seconds::float8) ELSE review_expires_at END
WHERE id = @id AND status = @from_status
RETURNING *;

-- name: UnlockTransfer :exec
UPDATE transfers
SET locked_until = now()
WHERE id = @id AND locked_until = @locked_until;

-- name: ListUnfinished :many
SELECT id, trace_context FROM transfers
WHERE (status IN ('pending', 'held', 'releasing') OR (status = 'in_review' AND review_expires_at <= now()))
    AND locked_until <= now() - make_interval(secs => @idle_seconds)
ORDER BY locked_until
LIMIT @batch_size;
