BEGIN;

-- With the amounts in the indexes, balances and statements are added up without reading the
-- table. Both need them: Postgres can't guess how few entries come after a snapshot, and would
-- read all of an account from the only index that has the amounts.
--
-- Not CONCURRENTLY: that waits for the other copies of the service, which are waiting for this
-- migration, and Postgres stops one of them. So payments wait while these build.
CREATE INDEX entries_account_id_id_covering_idx
    ON entries (account_id, id) INCLUDE (direction, amount);
CREATE INDEX entries_account_id_created_at_covering_idx
    ON entries (account_id, created_at, id) INCLUDE (direction, amount);
DROP INDEX entries_account_id_id_idx;
DROP INDEX entries_account_id_created_at_idx;

COMMIT;
