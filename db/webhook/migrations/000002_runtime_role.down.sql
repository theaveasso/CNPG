BEGIN;

REVOKE ALL ON ALL TABLES IN SCHEMA public FROM webhook_app;
REVOKE ALL ON SCHEMA public FROM webhook_app;

DO $$
BEGIN
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM webhook_app', current_database());
    EXECUTE format('GRANT CONNECT, TEMPORARY ON DATABASE %I TO PUBLIC', current_database());
    DROP ROLE webhook_app;
EXCEPTION WHEN dependent_objects_still_exist THEN
    NULL; -- another database on this server still uses it
END;
$$;

COMMIT;
