package wallet

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const problems = `
SELECT 'unbalanced: ' || currency FROM entries GROUP BY currency
HAVING sum(CASE direction WHEN 'debit' THEN amount ELSE -amount END) <> 0
UNION ALL
SELECT 'overdrawn: ' || b.account_id FROM account_balances b
JOIN accounts a ON a.id = b.account_id
WHERE a.kind = 'wallet' AND b.balance < 0
UNION ALL
SELECT 'holds account off: ' || b.currency FROM account_balances b
JOIN accounts a ON a.id = b.account_id
WHERE a.kind = 'system' AND a.name = 'holds' AND b.balance <> (
    SELECT coalesce(sum(h.amount), 0) FROM holds h
    WHERE h.currency = b.currency AND h.status = 'held')
UNION ALL
SELECT 'fx position off: ' || b.currency FROM account_balances b
JOIN accounts a ON a.id = b.account_id
WHERE a.kind = 'system' AND a.name = 'fx' AND b.balance <> (
    SELECT coalesce(sum(CASE WHEN q.sell_currency = b.currency THEN q.sell_amount ELSE -q.buy_amount END), 0)
    FROM fx_quotes q
    WHERE q.transaction_id IS NOT NULL AND b.currency IN (q.sell_currency, q.buy_currency))
UNION ALL
SELECT 'fx fees off: ' || b.currency FROM account_balances b
JOIN accounts a ON a.id = b.account_id
WHERE a.kind = 'system' AND a.name = 'fx_fees' AND b.balance <> (
    SELECT coalesce(sum(q.fee), 0) FROM fx_quotes q
    WHERE q.transaction_id IS NOT NULL AND q.sell_currency = b.currency)`

func checkBooks(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, _ := pool.Query(context.Background(), problems)
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("check the books: %v", err)
	}
	for _, p := range found {
		t.Error(p)
	}
}

func TestBooksBalanceUnderLoad(t *testing.T) {
	t.Parallel()
	const wallets, payments, start = 5, 300, 10_000
	pool := newTestPool(t)
	svc := NewService(NewStore(pool))
	var ids [wallets]string
	for i := range ids {
		_, ids[i] = newTestWallet(t, svc, start)
	}

	refused := 0
	for _, err := range inParallel(payments, func(int) error {
		i := rand.IntN(wallets)
		from, to := ids[i], ids[(i+1+rand.IntN(wallets-1))%wallets]
		hold := uuid.NewString()
		if _, err := svc.PlaceHold(t.Context(), hold, from, usd(rand.Int64N(2000)+1), 0); err != nil {
			return err
		}
		var err error
		switch rand.IntN(4) {
		case 0:
			_, err = svc.ReleaseHold(t.Context(), hold)
		case 1:
		default:
			_, err = svc.CaptureHold(t.Context(), hold, to)
		}
		return err
	}) {
		switch {
		case errors.Is(err, ErrInsufficientFunds):
			refused++
		case err != nil:
			t.Errorf("payment: %v", err)
		}
	}
	t.Logf("%d of %d payments refused for insufficient funds", refused, payments)

	var total int64
	err := pool.QueryRow(t.Context(), `
		SELECT (SELECT sum(balance) FROM account_balances WHERE account_id = ANY($1::uuid[]))
		     + (SELECT coalesce(sum(amount), 0) FROM holds WHERE wallet_id = ANY($1::uuid[]) AND status = 'held')`,
		ids[:]).Scan(&total)
	if err != nil {
		t.Fatalf("add up the money: %v", err)
	}
	if total != wallets*start {
		t.Errorf("wallets and open holds add up to %d, want %d", total, wallets*start)
	}
}
