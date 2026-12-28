-- name: CreateHold :one
INSERT INTO holds (id, wallet_id, amount, currency, hold_tx_id)
VALUES (@id, @wallet_id, @amount, @currency, @hold_tx_id)
RETURNING *;

-- name: GetHoldByID :one
SELECT * FROM holds
WHERE id = @id;
