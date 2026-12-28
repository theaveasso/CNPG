BEGIN;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM holds WHERE refund_of IS NOT NULL) THEN
        RAISE EXCEPTION 'there are refunds: without their link to the payment, it could be refunded again';
    END IF;
END;
$$;

ALTER TABLE holds DROP COLUMN refund_of;

COMMIT;
