BEGIN;

-- The service signs in as transfer_app, which can do what the service needs and nothing more.
-- -migrate gives it the password in TRANSFER_DATABASE_URL.
DO $$
BEGIN
    CREATE ROLE transfer_app NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- roles belong to the whole server, and another database can have it already
END;
$$;

DO $$
BEGIN
    -- Without this, every role could connect to every database.
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO transfer_app', current_database());
    IF to_regclass('schema_migrations') IS NOT NULL THEN
        GRANT SELECT ON schema_migrations TO transfer_app;
    END IF;
END;
$$;

GRANT USAGE ON SCHEMA public TO transfer_app;

GRANT SELECT, INSERT, UPDATE ON transfers, outbox TO transfer_app;
-- Decisions and the audit log only grow.
GRANT SELECT, INSERT ON risk_decisions, audit_log TO transfer_app;

COMMIT;
