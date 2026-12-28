BEGIN;

-- What the payment provider says it collected for us, one file per day.
CREATE TABLE settlement_files (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    day date NOT NULL,
    name text NOT NULL,
    sha256 bytea NOT NULL,
    lines integer NOT NULL,
    imported_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (day, sha256)
);

CREATE TABLE settlement_lines (
    provider_ref text PRIMARY KEY,
    file_id bigint NOT NULL REFERENCES settlement_files (id),
    reference text NOT NULL,
    amount bigint NOT NULL CHECK (amount > 0),
    currency text NOT NULL,
    paid_at timestamptz NOT NULL
);

COMMENT ON COLUMN settlement_files.day IS 'In UTC.';
COMMENT ON COLUMN settlement_lines.provider_ref IS 'The provider''s own ID for the payment.';
COMMENT ON COLUMN settlement_lines.reference IS 'Our transaction ID, as the provider sent it back.';

COMMIT;
