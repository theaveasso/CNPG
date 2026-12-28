BEGIN;

-- The service signs in as notification_app, which can do what the service needs and nothing more.
-- -migrate gives it the password in NOTIFICATION_DATABASE_URL.
DO $$
BEGIN
    CREATE ROLE notification_app NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- roles belong to the whole server, and another database can have it already
END;
$$;

DO $$
BEGIN
    -- Without this, every role could connect to every database.
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO notification_app', current_database());
    IF to_regclass('schema_migrations') IS NOT NULL THEN
        GRANT SELECT ON schema_migrations TO notification_app;
    END IF;
END;
$$;

GRANT USAGE ON SCHEMA public TO notification_app;

GRANT SELECT, INSERT ON notifications TO notification_app;
GRANT SELECT, INSERT, UPDATE (replayed_at) ON dead_letters TO notification_app;

COMMIT;
