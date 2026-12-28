-- A new enum value can't be used in the transaction that adds it, so the rest is in the next migration.
ALTER TYPE transfer_status ADD VALUE IF NOT EXISTS 'in_review' AFTER 'pending';
ALTER TYPE transfer_status ADD VALUE IF NOT EXISTS 'releasing' AFTER 'held';
