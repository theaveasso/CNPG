-- name: GetUserByID :one
SELECT * FROM users
WHERE id = @id;

-- name: GetUserByEmail :one
SELECT * FROM users
WHERE email = @email;

-- name: CreateUser :one
INSERT INTO users (email, password_hash)
VALUES (@email, @password_hash)
RETURNING *;

-- name: GrantRole :one
UPDATE users
SET roles = array_append(roles, @role::text)
WHERE email = @email AND NOT @role::text = ANY(roles)
RETURNING *;

-- name: RevokeRole :one
UPDATE users
SET roles = array_remove(roles, @role::text)
WHERE email = @email AND @role::text = ANY(roles)
RETURNING *;
