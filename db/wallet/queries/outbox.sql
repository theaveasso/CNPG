-- name: InsertOutboxEvent :exec
INSERT INTO outbox (event_id, subject, payload)
VALUES (@event_id, @subject, @payload);
