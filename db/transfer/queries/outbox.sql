-- name: InsertOutboxEvent :exec
INSERT INTO outbox (event_id, subject, payload, trace_context)
VALUES (@event_id, @subject, @payload, @trace_context);
