-- What a payment provider would report for one day of our deposits, for make provider-file.
SELECT 'pay_' || left(replace(e.transaction_id::text, '-', ''), 24) AS provider_ref,
    e.transaction_id AS reference,
    e.amount,
    e.currency,
    replace(date_trunc('seconds', e.created_at AT TIME ZONE 'UTC')::text, ' ', 'T') || 'Z' AS paid_at
FROM entries e
JOIN accounts a ON a.id = e.account_id
WHERE a.kind = 'system' AND a.name = 'settlement' AND e.direction = 'debit'
    AND (e.created_at AT TIME ZONE 'UTC')::date = coalesce(nullif(:'day', '')::date, (now() AT TIME ZONE 'UTC')::date)
ORDER BY e.id;
