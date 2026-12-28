-- name: CreateRefreshToken :exec
INSERT INTO refresh_tokens (user_id, token_hash, family_id, parent_id, expires_at)
VALUES (@user_id, @token_hash, @family_id, @parent_id, @expires_at);

-- name: GetRefreshTokenForUpdate :one
SELECT * FROM refresh_tokens
WHERE token_hash = @token_hash
FOR UPDATE;

-- name: RotateRefreshToken :exec
UPDATE refresh_tokens
SET rotated_at = now()
WHERE id = @id;

-- name: RevokeFamily :execrows
UPDATE refresh_tokens
SET revoked_at = now()
WHERE family_id = @family_id AND revoked_at IS NULL;

-- name: RevokeFamilyOf :many
UPDATE refresh_tokens
SET revoked_at = now()
WHERE
    revoked_at IS NULL
    AND family_id = (SELECT t.family_id FROM refresh_tokens t WHERE t.token_hash = @token_hash)
RETURNING user_id;
