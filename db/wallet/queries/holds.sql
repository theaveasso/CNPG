-- name: CreateHold :one
INSERT INTO holds (id, wallet_id, amount, currency, hold_tx_id)
VALUES (@id, @wallet_id, @amount, @currency, @hold_tx_id)
RETURNING *;

-- name: GetHoldByID :one
SELECT * FROM holds
WHERE id = @id;

-- name: LockHold :one
SELECT * FROM holds
WHERE id = @id
FOR UPDATE;

-- name: SettleHold :one
UPDATE holds
SET status = @status, settled_to = @settled_to, settle_tx_id = @settle_tx_id, settled_at = now()
WHERE id = @id
RETURNING *;
