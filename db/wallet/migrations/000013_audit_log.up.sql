BEGIN;

-- Who did what, in the order it happened. Each record has the hash of the one before it, so
-- changing or removing one breaks the chain: -verify-audit finds where.
CREATE TABLE audit_log (
    seq bigint PRIMARY KEY CHECK (seq > 0),
    at timestamptz NOT NULL,
    actor text NOT NULL,
    action text NOT NULL,
    target text NOT NULL,
    details json NOT NULL,
    client text NOT NULL,
    request_id text NOT NULL,
    trace_id text NOT NULL,
    prev_hash bytea NOT NULL,
    hash bytea NOT NULL
);

CREATE INDEX audit_log_target_idx ON audit_log (target, seq);
CREATE INDEX audit_log_actor_idx ON audit_log (actor, seq);

CREATE FUNCTION forbid_audit_changes() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'the audit log is append only' USING ERRCODE = 'restrict_violation';
END;
$$;

CREATE TRIGGER audit_log_append_only
    BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION forbid_audit_changes();

CREATE TRIGGER audit_log_no_truncate
    BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_audit_changes();

COMMENT ON COLUMN audit_log.actor IS 'user:<id>, operator:<name on the computer that ran a command>, or anonymous.';
COMMENT ON COLUMN audit_log.details IS 'json and not jsonb, which would change the text that was hashed.';

COMMIT;
