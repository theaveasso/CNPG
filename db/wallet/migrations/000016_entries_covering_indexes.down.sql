BEGIN;

CREATE INDEX entries_account_id_id_idx ON entries (account_id, id);
CREATE INDEX entries_account_id_created_at_idx ON entries (account_id, created_at, id);
DROP INDEX entries_account_id_id_covering_idx;
DROP INDEX entries_account_id_created_at_covering_idx;

COMMIT;
