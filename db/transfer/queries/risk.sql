-- name: InsertScreening :execrows
INSERT INTO risk_decisions (transfer_id, decision, findings, signals)
VALUES (@transfer_id, @decision, @findings, @signals)
ON CONFLICT (transfer_id) WHERE decision IN ('allow', 'review', 'deny') DO NOTHING;

-- name: GetScreening :one
SELECT decision FROM risk_decisions
WHERE transfer_id = @transfer_id AND decision IN ('allow', 'review', 'deny');

-- name: InsertVerdict :exec
INSERT INTO risk_decisions (transfer_id, decision, decided_by, note)
VALUES (@transfer_id, @decision, @decided_by, @note);

-- name: ListDecisions :many
SELECT * FROM risk_decisions
WHERE transfer_id = ANY(@transfer_ids::uuid[])
ORDER BY id;

-- name: SetReceiver :exec
UPDATE transfers
SET receiver_id = @receiver_id
WHERE id = @id;

-- name: PaidBefore :one
SELECT EXISTS (
    SELECT 1 FROM transfers
    WHERE owner_id = @owner_id AND to_wallet_id = @to_wallet_id AND status = 'completed'
        AND refund_of IS NULL
);

-- name: ListRecent :many
SELECT id, amount, currency, created_at FROM transfers
WHERE owner_id = @owner_id AND status <> 'failed' AND refund_of IS NULL
    AND created_at > now() - make_interval(secs => @window_seconds::float8);

-- name: ListInReview :many
SELECT * FROM transfers
WHERE status = 'in_review' AND review_expires_at > now()
ORDER BY review_expires_at
LIMIT @page_size;

-- name: DecideReview :one
UPDATE transfers
SET status = @status, failure_code = @failure_code, updated_at = now(), locked_until = now()
WHERE id = @id AND status = 'in_review' AND review_expires_at > now()
RETURNING *;
