-- name: SumRefunds :many
SELECT refund_of::uuid AS transfer_id,
    coalesce(sum(amount) FILTER (WHERE status = 'completed'), 0)::bigint AS refunded,
    sum(amount)::bigint AS claimed
FROM transfers
WHERE refund_of = ANY(@transfer_ids::uuid[]) AND status <> 'failed'
GROUP BY refund_of;
