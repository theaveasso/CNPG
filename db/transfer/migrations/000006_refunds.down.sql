BEGIN;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM transfers WHERE refund_of IS NOT NULL) THEN
        RAISE EXCEPTION 'there are refunds: without their link to the transfer, it could be refunded again';
    END IF;
END;
$$;

ALTER TABLE transfers DROP COLUMN refund_of;

COMMIT;
