-- name: SaveUser :exec
INSERT INTO users (id, email)
VALUES (@id, @email)
ON CONFLICT (id) DO UPDATE SET email = excluded.email;

-- name: SaveWallet :exec
INSERT INTO wallets (id, owner_id)
VALUES (@id, @owner_id)
ON CONFLICT (id) DO NOTHING;

-- name: GetUserEmail :one
SELECT email FROM users
WHERE id = @id;

-- name: GetWalletOwner :one
SELECT owner_id FROM wallets
WHERE id = @id;

-- name: QueueEmail :exec
INSERT INTO emails (event_id, user_id, recipient, subject, body)
VALUES (@event_id, @user_id, @recipient, @subject, @body)
ON CONFLICT (event_id, user_id) DO NOTHING;

-- name: ClaimEmail :one
UPDATE emails
SET attempts = attempts + 1,
    next_attempt_at = now() + least(interval '30 seconds' * power(2, least(attempts, 10)), interval '1 hour')
WHERE id = (
    SELECT e.id FROM emails e
    WHERE e.status = 'pending' AND e.next_attempt_at <= now()
    ORDER BY e.next_attempt_at
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: MarkSent :exec
UPDATE emails
SET status = 'sent', sent_at = now(), last_error = ''
WHERE id = @id;

-- name: MarkError :exec
UPDATE emails
SET status = @status, last_error = @last_error
WHERE id = @id AND status = 'pending';
