BEGIN;

DELETE FROM accounts WHERE kind = 'system' AND name = 'holds';
DROP TABLE IF EXISTS holds;
DROP TYPE IF EXISTS hold_status;

COMMIT;
