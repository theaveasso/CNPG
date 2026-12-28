BEGIN;

-- The service signs in as webhook_app, which can do what the service needs and nothing more.
-- -migrate gives it the password in WEBHOOK_DATABASE_URL.
DO $$
BEGIN
    CREATE ROLE webhook_app NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- roles belong to the whole server, and another database can have it already
END;
$$;

DO $$
BEGIN
    -- Without this, every role could connect to every database.
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO webhook_app', current_database());
    IF to_regclass('schema_migrations') IS NOT NULL THEN
        GRANT SELECT ON schema_migrations TO webhook_app;
    END IF;
END;
$$;

GRANT USAGE ON SCHEMA public TO webhook_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON webhook_endpoints, webhook_secrets, webhook_deliveries TO webhook_app;
-- Old attempts go with their delivery.
GRANT SELECT, INSERT ON webhook_attempts TO webhook_app;

COMMIT;
