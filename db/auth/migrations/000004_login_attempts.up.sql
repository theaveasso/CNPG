BEGIN;

-- Sign-ins that failed lately, by account and by address. There is a row for an account that
-- doesn't exist too, so the limits don't show which ones do.
CREATE TABLE login_attempts (
    kind text NOT NULL CHECK (kind IN ('account', 'address')),
    -- A hash: people type their password in the email field.
    key bytea NOT NULL,
    failures integer NOT NULL DEFAULT 0,
    last_at timestamptz NOT NULL DEFAULT now(),
    blocked_until timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (kind, key)
);

CREATE INDEX login_attempts_last_at_idx ON login_attempts (last_at);

COMMIT;
