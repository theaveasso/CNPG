-- name: CreateHold :one
INSERT INTO holds (id, wallet_id, amount, currency, hold_tx_id, refund_of, expires_at)
VALUES (@id, @wallet_id, @amount, @currency, @hold_tx_id, sqlc.narg('refund_of'),
    CASE WHEN @ttl_seconds::bigint > 0 THEN now() + make_interval(secs => @ttl_seconds::bigint) END)
RETURNING *;

-- name: GetHoldByID :one
SELECT * FROM holds
WHERE id = @id;

-- name: SumRefundHolds :one
SELECT coalesce(sum(amount), 0)::bigint AS total FROM holds
WHERE refund_of = @id::uuid AND status <> 'released';

-- name: LockHold :one
SELECT sqlc.embed(holds), coalesce(expires_at <= clock_timestamp(), false)::bool AS expired
FROM holds
WHERE id = @id
FOR UPDATE;

-- name: SettleHold :one
UPDATE holds
SET status = @status, settled_to = @settled_to, settle_tx_id = @settle_tx_id, settled_at = now()
WHERE id = @id
RETURNING *;

-- name: ListExpiredHolds :many
SELECT id FROM holds
WHERE status = 'held' AND expires_at <= now()
ORDER BY expires_at
LIMIT @batch_size;
