-- name: InsertNotification :execrows
INSERT INTO notifications (event_id, user_id, recipient, subject)
VALUES (@event_id, @user_id, @recipient, @subject)
ON CONFLICT (event_id) DO NOTHING;

-- name: InsertDeadLetter :exec
INSERT INTO dead_letters (stream, seq, subject, payload, error, deliveries)
VALUES (@stream, @seq, @subject, @payload, @error, @deliveries)
ON CONFLICT (stream, seq) DO NOTHING;

-- name: ListDeadLetters :many
SELECT * FROM dead_letters
WHERE replayed_at IS NULL
ORDER BY failed_at;

-- name: MarkReplayed :exec
UPDATE dead_letters
SET replayed_at = now()
WHERE stream = @stream AND seq = @seq;
