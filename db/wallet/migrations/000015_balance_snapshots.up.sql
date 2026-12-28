BEGIN;

-- What each account's entries add up to, up to last_entry_id. A balance is this and the entries
-- after it, so it stays fast however long the history is. It is only a copy: without a row, a
-- balance is every entry added up, as before.
CREATE TABLE balance_snapshots (
    account_id uuid PRIMARY KEY REFERENCES accounts (id),
    last_entry_id bigint NOT NULL,
    balance bigint NOT NULL,
    taken_at timestamptz NOT NULL DEFAULT now()
);

CREATE OR REPLACE VIEW account_balances AS
SELECT
    a.id AS account_id,
    a.name,
    a.currency,
    (coalesce(s.balance, 0) + since.amount)::bigint AS balance
FROM accounts a
LEFT JOIN balance_snapshots s ON s.account_id = a.id
CROSS JOIN LATERAL (
    SELECT coalesce(sum(CASE WHEN e.direction = a.normal_balance THEN e.amount ELSE -e.amount END), 0) AS amount
    FROM entries e
    WHERE e.account_id = a.id AND e.id > coalesce(s.last_entry_id, 0)
) AS since;

GRANT SELECT, INSERT, UPDATE ON balance_snapshots TO wallet_app;

COMMIT;
