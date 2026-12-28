BEGIN;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM fx_quotes WHERE transaction_id IS NOT NULL) THEN
        RAISE EXCEPTION 'some quotes were used: without them, nothing explains the conversions in the ledger';
    END IF;
END;
$$;

DROP TABLE IF EXISTS fx_quotes;

-- An account with history stays, because entries are append-only.
DELETE FROM accounts a
WHERE a.kind = 'system' AND a.name IN ('fx', 'fx_fees')
    AND NOT EXISTS (SELECT 1 FROM entries e WHERE e.account_id = a.id);

COMMIT;
