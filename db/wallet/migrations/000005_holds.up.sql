BEGIN;

CREATE TYPE hold_status AS ENUM ('held', 'captured', 'released');

CREATE TABLE holds (
    id uuid PRIMARY KEY,
    wallet_id uuid NOT NULL,
    amount bigint NOT NULL CHECK (amount > 0),
    currency text NOT NULL,
    status hold_status NOT NULL DEFAULT 'held',
    hold_tx_id uuid NOT NULL REFERENCES transactions (id),
    settled_to uuid REFERENCES accounts (id),
    settle_tx_id uuid REFERENCES transactions (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    settled_at timestamptz,
    FOREIGN KEY (wallet_id, currency) REFERENCES accounts (id, currency),
    CHECK ((status = 'held') = (settle_tx_id IS NULL))
);

INSERT INTO accounts (kind, name, currency, normal_balance)
VALUES
    ('system', 'holds', 'USD', 'credit'),
    ('system', 'holds', 'KHR', 'credit');

COMMIT;
