BEGIN;

CREATE TABLE outbox (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id uuid NOT NULL UNIQUE,
    subject text NOT NULL,
    payload json NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);

CREATE INDEX outbox_unpublished_idx ON outbox (seq) WHERE published_at IS NULL;

-- Announce the users who registered before this table existed.
INSERT INTO outbox (event_id, subject, payload)
SELECT e.id, 'auth.user.registered.v1', json_build_object(
    'id', e.id,
    'type', 'auth.user.registered.v1',
    'aggregate_id', e.user_id,
    'occurred_at', e.created_at,
    'data', json_build_object('id', e.user_id, 'email', e.email)
)
FROM (SELECT gen_random_uuid() AS id, id AS user_id, email, created_at FROM users ORDER BY created_at) e;

COMMIT;
