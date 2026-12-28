-- name: CreateTransaction :one
INSERT INTO transactions (description)
VALUES ($1)
RETURNING *;

-- name: CreateEntry :one
INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: ListEntriesByAccount :many
SELECT e.*, t.description
FROM entries e
JOIN transactions t ON t.id = e.transaction_id
WHERE e.account_id = @account_id
    AND e.id < @before_id
ORDER BY e.id DESC
LIMIT @page_size;
