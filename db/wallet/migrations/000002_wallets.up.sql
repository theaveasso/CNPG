BEGIN;

-- A wallet belongs to a customer.
-- A system belongs to us: money.
CREATE TYPE account_kind AS ENUM ('wallet', 'system');

ALTER TABLE accounts ADD COLUMN kind account_kind NOT NULL DEFAULT 'wallet';
UPDATE accounts SET kind = 'system' WHERE owner_id IS NULL;
ALTER TABLE accounts ALTER COLUMN kind DROP DEFAULT;

-- Wallets always have an owner, and system accounts never do.
ALTER TABLE accounts ADD CONSTRAINT accounts_kind_owner_check
    CHECK ((kind = 'wallet') = (owner_id IS NOT NULL));

-- One wallet per owner and currency.
-- One system account per name and currency
CREATE UNIQUE INDEX accounts_wallet_owner_currency_idx
    ON accounts (owner_id, currency) WHERE kind = 'wallet';
CREATE UNIQUE INDEX accounts_system_name_currency_idx
    ON accounts (name, currency) WHERE kind = 'system';

-- Deposits are funded from a settlement account.
INSERT INTO accounts (kind, name, currency, normal_balance)
VALUES
    ('system', 'settlement', 'USD', 'debit'),
    ('system', 'settlement', 'KHR', 'debit')
ON CONFLICT (name, currency) WHERE kind = 'system' DO NOTHING;

CREATE INDEX entries_account_id_id_idx ON entries (account_id, id);
DROP INDEX entries_account_id_idx;

COMMIT;
