-- name: LastEntry :one
SELECT coalesce(max(id), 0)::bigint AS id FROM entries;

-- name: NextTransactionID :one
-- Higher than that of any transaction that has started to write.
SELECT CAST(pg_current_xact_id() AS text) AS transaction_id;

-- name: AllFinishedBefore :one
-- Whether every transaction up to this one has committed or rolled back.
SELECT (pg_snapshot_xmin(pg_current_snapshot()) > CAST(@transaction_id::text AS xid8))::bool AS finished;

-- name: SnapshotBalances :execrows
-- Only accounts with entries since the last snapshots. Each one goes on from its own snapshot.
INSERT INTO balance_snapshots (account_id, last_entry_id, balance)
SELECT a.id, @last_entry_id::bigint, coalesce(old.balance, 0) + since.amount
FROM (
    SELECT DISTINCT account_id FROM entries
    WHERE id > (SELECT coalesce(max(last_entry_id), 0) FROM balance_snapshots) AND id <= @last_entry_id
) AS moved
JOIN accounts a ON a.id = moved.account_id
LEFT JOIN balance_snapshots old ON old.account_id = a.id
CROSS JOIN LATERAL (
    SELECT coalesce(sum(CASE WHEN e.direction = a.normal_balance THEN e.amount ELSE -e.amount END), 0) AS amount
    FROM entries e
    WHERE e.account_id = a.id AND e.id > coalesce(old.last_entry_id, 0) AND e.id <= @last_entry_id
) AS since
ON CONFLICT (account_id) DO UPDATE
SET last_entry_id = excluded.last_entry_id, balance = excluded.balance, taken_at = excluded.taken_at;
