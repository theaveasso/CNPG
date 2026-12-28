BEGIN;

DROP TABLE IF EXISTS fx_quotes;

-- An account with history stays, because entries are append-only.
DELETE FROM accounts a
WHERE a.kind = 'system' AND a.name IN ('fx', 'fx_fees')
    AND NOT EXISTS (SELECT 1 FROM entries e WHERE e.account_id = a.id);

COMMIT;
