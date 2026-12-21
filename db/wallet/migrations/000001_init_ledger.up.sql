-- Double-entry ledger schema.
--
-- Rules enforced by the database:
-- 1. Every transaction has at least one entry and balance to zero
--    per currency (checked at COMMIT by deferred constraint triggers)
-- 2. An entry's currency must match its account's currency
-- 3. transactions and entries are append-only; to correct a mistake,
--    post a reversing transaction.
--
-- Amounts are positive integers in minor units
--
BEGIN;

-- Which side of the ledger an entry (or an account's normal balance) is on.
CREATE TYPE entry_direction AS ENUM ('debit', 'credit');

CREATE TABLE accounts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id uuid,
    name text NOT NULL CHECK (name <> ''),
    currency text NOT NULL check (currency ~ '^[A-Z]{3}$'),
    normal_balance entry_direction NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, currency)
);

-- Used by Look up all accounts belonging to one owner
CREATE INDEX accounts_owner_id_idx ON accounts (owner_id);

-- A transaction is only a header; the money movement lives in entries.
CREATE TABLE transactions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    description text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE entries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transaction_id uuid NOT NULL REFERENCES transactions (id),
    account_id uuid NOT NULL,
    direction entry_direction NOT NULL,
    amount bigint NOT NULL CHECK (amount > 0),
    currency text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (account_id, currency) REFERENCES accounts (id, currency)
);

-- Used by the balance check (all entries of one transaction).
CREATE INDEX entries_transaction_id_idx ON entries (transaction_id);

-- Used by the account_balances view (all entries of one account).
CREATE INDEX entries_account_id_idx ON entries (account_id);


CREATE FUNCTION check_transaction_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    tx_id uuid;
BEGIN
    IF TG_TABLE_NAME = 'transactions' THEN
        tx_id := NEW.id;
    ELSE
        tx_id := NEW.transaction_id;
    END IF;

    -- A transaction header with no entries is meaningless
    IF NOT EXISTS (SELECT 1 FROM entries WHERE transaction_id = tx_id) THEN
        RAISE EXCEPTION 'transaction % has no entries', tx_id
            USING ERRCODE = 'check_violation';
    END IF;

    -- Debits count as positive and credits as negative. Each currency
    -- must sum to zero on its own; any group that does not is an error
    IF EXISTS (
        SELECT 1
        FROM entries
        WHERE transaction_id = tx_id
        GROUP BY currency
        HAVING sum(CASE direction WHEN 'debit' THEN amount ELSE -amount END) <> 0
    ) THEN
        RAISE EXCEPTION 'transaction % is not balanced', tx_id
            USING ERRCODE = 'check_violation';
    END IF;

    RETURN NULL;
END;
$$;

-- Catches a transaction inserted with no entries at all.
CREATE CONSTRAINT TRIGGER transactions_balanced
    AFTER INSERT ON transactions
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_transaction_balanced();

-- Catches entries that leave their transaction unbalanced.
CREATE CONSTRAINT TRIGGER entries_balanced
    AFTER INSERT ON entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_transaction_balanced();

-- Always raises, so any statement that fires it is rejected
CREATE FUNCTION forbid_ledger_changes() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append only, post a reversing transaction instead', TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END;
$$;

-- Block UPDATE and DELETE row by row.
CREATE TRIGGER transactions_append_only
    BEFORE UPDATE OR DELETE ON transactions
    FOR EACH ROW EXECUTE FUNCTION forbid_ledger_changes();

CREATE TRIGGER entries_append_only
    BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION forbid_ledger_changes();

-- TRUNCATE does not fire row-level triggers, so it needs its own statement-level triggers.
CREATE TRIGGER transactions_no_truncate
    BEFORE TRUNCATE ON transactions
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_ledger_changes();

CREATE TRIGGER entries_no_truncate
    BEFORE TRUNCATE ON entries
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_ledger_changes();

-- Balance per account, computed from entries on every read.
-- An entry on the account's normal side adds to the balance; one on the opposite side subtracts.
-- LEFT JOIN + coalesce makes accounts with no entries show 0 instead of being missing.
-- GROUP BY a.id is enough because id is the pk.
CREATE VIEW account_balances AS
SELECT
    a.id AS account_id,
    a.name,
    a.currency,
    coalesce(sum(
        CASE WHEN e.direction = a.normal_balance THEN e.amount ELSE -e.amount END
    ), 0)::BIGINT AS balance
FROM accounts as a
LEFT JOIN entries e ON e.account_id = a.id
GROUP BY a.id;

COMMENT ON TABLE accounts IS 'Ledger accounts. One currency per account.';
COMMENT ON COLUMN accounts.normal_balance IS 'Side that increases the balance: debit for assets/expenses, credit for liabilities/income/equity.';
COMMENT ON TABLE transactions IS 'Append-only. Groups entries that must balance to zero per currency.';
COMMENT ON TABLE entries IS 'Append-only. One debit or credit line of a transaction.';
COMMENT ON COLUMN entries.amount IS 'Positive amount in minor units (e.g. cents). Direction gives the sign.';
COMMENT ON VIEW account_balances IS 'Current balance per account, signed relative to its normal balance.';

COMMIT;
