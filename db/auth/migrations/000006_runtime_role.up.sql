BEGIN;

-- The service signs in as auth_app, which can do what the service needs and nothing more.
-- -migrate gives it the password in AUTH_DATABASE_URL.
DO $$
BEGIN
    CREATE ROLE auth_app NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL; -- roles belong to the whole server, and another database can have it already
END;
$$;

DO $$
BEGIN
    -- Without this, every role could connect to every database.
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO auth_app', current_database());
    IF to_regclass('schema_migrations') IS NOT NULL THEN
        GRANT SELECT ON schema_migrations TO auth_app;
    END IF;
END;
$$;

GRANT USAGE ON SCHEMA public TO auth_app;

-- Not the roles: only the command that grants them can write that column, and it signs in as
-- the owner. A bug in the service can't make anyone a reviewer.
GRANT SELECT, INSERT (email, password_hash) ON users TO auth_app;
GRANT SELECT, INSERT, UPDATE (rotated_at, revoked_at) ON refresh_tokens TO auth_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON login_attempts TO auth_app;
GRANT SELECT, INSERT ON audit_log TO auth_app;

COMMIT;
