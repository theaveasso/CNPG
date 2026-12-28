BEGIN;

CREATE TYPE transfer_status AS ENUM ('pending', 'held', 'completed', 'failed');

CREATE TABLE transfers (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    idempotency_key text NOT NULL,
    from_wallet_id uuid NOT NULL,
    to_wallet_id uuid NOT NULL,
    amount bigint NOT NULL CHECK (amount > 0),
    currency text NOT NULL,
    status transfer_status NOT NULL DEFAULT 'pending',
    failure_code text NOT NULL DEFAULT '',
    locked_until timestamptz NOT NULL DEFAULT now(),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (owner_id, idempotency_key),
    CHECK (from_wallet_id <> to_wallet_id),
    CHECK ((status = 'failed') = (failure_code <> ''))
);

CREATE INDEX transfers_unfinished_idx ON transfers (locked_until)
    WHERE status IN ('pending', 'held');

COMMIT;
