BEGIN;

-- Used by statements, which read one account's entries for a range of days.
CREATE INDEX entries_account_id_created_at_idx ON entries (account_id, created_at, id);

COMMIT;
