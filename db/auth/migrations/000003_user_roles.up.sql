BEGIN;

-- What a user may do besides using their own wallets. Tokens carry it.
ALTER TABLE users ADD COLUMN roles text[] NOT NULL DEFAULT '{}' CHECK (roles <@ ARRAY['reviewer']);

COMMIT;
