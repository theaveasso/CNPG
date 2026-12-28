BEGIN;

DROP TABLE IF EXISTS audit_log;

DROP FUNCTION IF EXISTS forbid_audit_changes();

COMMIT;
