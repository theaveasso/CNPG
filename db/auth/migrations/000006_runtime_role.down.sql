BEGIN;

REVOKE ALL ON ALL TABLES IN SCHEMA public FROM auth_app;
REVOKE ALL ON SCHEMA public FROM auth_app;

DO $$
BEGIN
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM auth_app', current_database());
    EXECUTE format('GRANT CONNECT, TEMPORARY ON DATABASE %I TO PUBLIC', current_database());
    DROP ROLE auth_app;
EXCEPTION WHEN dependent_objects_still_exist THEN
    NULL; -- another database on this server still uses it
END;
$$;

COMMIT;
