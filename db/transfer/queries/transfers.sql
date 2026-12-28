-- name: CreateTransfer :exec
INSERT INTO transfers (id, owner_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, trace_context)
VALUES (@id, @owner_id, @idempotency_key, @from_wallet_id, @to_wallet_id, @amount, @currency, @trace_context)
ON CONFLICT (owner_id, idempotency_key) DO NOTHING;

-- name: GetTransferByKey :one
SELECT * FROM transfers
WHERE owner_id = @owner_id AND idempotency_key = @idempotency_key;

-- name: ClaimTransfer :one
UPDATE transfers
SET locked_until = now() + make_interval(secs => @lease_seconds)
WHERE id = @id AND status IN ('pending', 'held') AND locked_until <= now()
RETURNING *;

-- name: MoveTransfer :one
UPDATE transfers
SET status = @status, failure_code = @failure_code, updated_at = now()
WHERE id = @id
RETURNING *;

-- name: UnlockTransfer :exec
UPDATE transfers
SET locked_until = now()
WHERE id = @id;

-- name: ListUnfinished :many
SELECT id, trace_context FROM transfers
WHERE status IN ('pending', 'held')
    AND locked_until <= now() - make_interval(secs => @idle_seconds)
ORDER BY locked_until
LIMIT @batch_size;
