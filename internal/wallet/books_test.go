package wallet

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func checkBooks(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	r, err := NewStore(pool).Reconcile(context.Background())
	if err != nil {
		t.Fatalf("check the books: %v", err)
	}
	for _, d := range r.Discrepancies {
		t.Errorf("%s: %s has %d %s, want %d", d.Check, d.Ref, d.Actual, d.Currency, d.Expected)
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
