BEGIN;

-- fx is our position in each currency: it takes what customers sell and pays what they
-- buy, so the spread stays in it. fx_fees is what we earned in fees.
INSERT INTO accounts (kind, name, currency, normal_balance)
VALUES
    ('system', 'fx', 'USD', 'credit'),
    ('system', 'fx', 'KHR', 'credit'),
    ('system', 'fx_fees', 'USD', 'credit'),
    ('system', 'fx_fees', 'KHR', 'credit')
ON CONFLICT (name, currency) WHERE kind = 'system' DO NOTHING;

CREATE TABLE fx_quotes (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    from_wallet_id uuid NOT NULL,
    to_wallet_id uuid NOT NULL,
    sell_currency text NOT NULL,
    sell_amount bigint NOT NULL CHECK (sell_amount > 0),
    buy_currency text NOT NULL,
    buy_amount bigint NOT NULL CHECK (buy_amount > 0),
    fee bigint NOT NULL CHECK (fee >= 0),
    spread bigint NOT NULL CHECK (spread >= 0),
    base_currency text NOT NULL,
    mid_price bigint NOT NULL CHECK (mid_price > 0),
    price bigint NOT NULL CHECK (price > 0),
    rate_source text NOT NULL,
    rate_as_of timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    transaction_id uuid UNIQUE REFERENCES transactions (id),
    FOREIGN KEY (from_wallet_id, sell_currency) REFERENCES accounts (id, currency),
    FOREIGN KEY (to_wallet_id, buy_currency) REFERENCES accounts (id, currency),
    CHECK (sell_currency <> buy_currency),
    CHECK (base_currency IN (sell_currency, buy_currency)),
    CHECK (expires_at > created_at)
);

CREATE INDEX fx_quotes_unused_idx ON fx_quotes (expires_at) WHERE transaction_id IS NULL;

COMMENT ON COLUMN fx_quotes.fee IS 'In the sell currency, on top of sell_amount.';
COMMENT ON COLUMN fx_quotes.spread IS 'In the buy currency, already taken out of buy_amount.';
COMMENT ON COLUMN fx_quotes.price IS 'What one base_currency costs in the other currency, in ten-billionths. mid_price is the same before the spread.';
COMMENT ON COLUMN fx_quotes.transaction_id IS 'The conversion that used the quote.';

COMMIT;
