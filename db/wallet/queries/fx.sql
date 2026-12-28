-- name: CreateQuote :one
INSERT INTO fx_quotes (id, owner_id, from_wallet_id, to_wallet_id, sell_currency, sell_amount,
    buy_currency, buy_amount, fee, spread, base_currency, mid_price, price, rate_source, rate_as_of, expires_at)
VALUES (@id, @owner_id, @from_wallet_id, @to_wallet_id, @sell_currency, @sell_amount,
    @buy_currency, @buy_amount, @fee, @spread, @base_currency, @mid_price, @price, @rate_source, @rate_as_of,
    now() + make_interval(secs => @ttl_seconds::float8))
RETURNING *;

-- name: GetQuote :one
SELECT sqlc.embed(fx_quotes), (expires_at <= clock_timestamp())::bool AS expired
FROM fx_quotes
WHERE id = @id;

-- name: LockQuote :one
SELECT sqlc.embed(fx_quotes), (expires_at <= clock_timestamp())::bool AS expired
FROM fx_quotes
WHERE id = @id
FOR UPDATE;

-- name: UseQuote :one
UPDATE fx_quotes
SET transaction_id = @transaction_id
WHERE id = @id AND transaction_id IS NULL
RETURNING *;

-- name: DeleteOldQuotes :execrows
-- Unused ones only, a day after they expire. A used one explains a conversion in the ledger.
DELETE FROM fx_quotes
WHERE id IN (
    SELECT q.id FROM fx_quotes q
    WHERE q.transaction_id IS NULL AND q.expires_at < now() - interval '1 day'
    ORDER BY q.expires_at
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED);
