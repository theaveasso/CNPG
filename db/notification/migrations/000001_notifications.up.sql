BEGIN;

-- The address book, filled from auth and wallet events.
CREATE TABLE users (
    id uuid PRIMARY KEY,
    email text NOT NULL
);

CREATE TABLE wallets (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL
);

CREATE TYPE email_status AS ENUM ('pending', 'sent', 'failed');

CREATE TABLE emails (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id uuid NOT NULL,
    user_id uuid NOT NULL,
    recipient text NOT NULL,
    subject text NOT NULL,
    body text NOT NULL,
    status email_status NOT NULL DEFAULT 'pending',
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz,
    UNIQUE (event_id, user_id),
    CHECK ((status = 'sent') = (sent_at IS NOT NULL))
);

CREATE INDEX emails_pending_idx ON emails (next_attempt_at) WHERE status = 'pending';

COMMIT;
