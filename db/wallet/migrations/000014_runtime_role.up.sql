BEGIN;

-- The service signs in as wallet_app, which can do what the service needs and nothing more.
-- -migrate gives it the password in WALLET_DATABASE_URL.
DO $$
BEGIN
    CREATE ROLE wallet_app NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- roles belong to the whole server, and another database can have it already
END;
$$;

DO $$
BEGIN
    -- Without this, every role could connect to every database.
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO wallet_app', current_database());
    IF to_regclass('schema_migrations') IS NOT NULL THEN
        GRANT SELECT ON schema_migrations TO wallet_app;
    END IF;
END;
$$;

GRANT USAGE ON SCHEMA public TO wallet_app;

-- The ledger only grows.
GRANT SELECT, INSERT ON transactions, entries, settlement_files, settlement_lines, audit_log TO wallet_app;
GRANT SELECT ON account_balances TO wallet_app;
-- Locking a wallet needs the right to update some column. Its owner and currency stay fixed.
GRANT SELECT, INSERT, UPDATE (name) ON accounts TO wallet_app;
GRANT SELECT, INSERT, UPDATE ON holds TO wallet_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON idempotency_keys, outbox, fx_quotes, job_runs TO wallet_app;

COMMIT;
