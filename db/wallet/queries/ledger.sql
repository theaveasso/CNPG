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

-- name: BalanceBefore :one
-- Counts back from the balance now, because most statements are about the last weeks.
SELECT (b.balance - coalesce((
    SELECT sum(CASE WHEN e.direction = a.normal_balance THEN e.amount ELSE -e.amount END)
    FROM entries e
    WHERE e.account_id = a.id AND e.created_at >= @before
), 0))::bigint AS balance
FROM accounts a
JOIN account_balances b ON b.account_id = a.id
WHERE a.id = @account_id;

-- name: ListEntriesBetween :many
-- Oldest first, after the entry (after_time, after_id).
SELECT e.id, e.created_at, e.transaction_id, t.description, e.direction, e.amount
FROM entries e
JOIN transactions t ON t.id = e.transaction_id
WHERE e.account_id = @account_id
    AND e.created_at < @until
    AND (e.created_at, e.id) > (@after_time::timestamptz, @after_id::bigint)
ORDER BY e.created_at, e.id
LIMIT @page_size;

-- name: TrialBalance :many
-- Customer wallets are one line. The last line of each currency is its total.
SELECT currency, coalesce(account, 'total')::text AS account,
    sum(debit)::bigint AS debits, sum(credit)::bigint AS credits
FROM (
    SELECT a.currency,
        CASE a.kind WHEN 'wallet' THEN 'customer wallets' ELSE a.name END AS account,
        CASE e.direction WHEN 'debit' THEN e.amount ELSE 0 END AS debit,
        CASE e.direction WHEN 'credit' THEN e.amount ELSE 0 END AS credit
    FROM entries e
    JOIN accounts a ON a.id = e.account_id
    WHERE e.created_at < @before
) AS lines
GROUP BY currency, ROLLUP (account)
ORDER BY currency, account IS NULL, account;
